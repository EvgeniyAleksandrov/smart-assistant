package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/restapi"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/spf13/cobra"
)

type CatalogClient interface {
	ListMeetings(context.Context, string) ([]domain.MeetingListItem, error)
	FindMeetings(context.Context, string, string) ([]domain.SearchResult, error)
	GetMeetingStatus(context.Context, string, int64) (domain.ProcessingJob, error)
	GetTranscription(context.Context, string, int64) (domain.Transcription, error)
	GetSummary(context.Context, string, int64) (domain.Summary, error)
	SubmitQuestion(context.Context, string, int64, string) (domain.ChatRequest, error)
	ChatResult(context.Context, string, domain.ChatRequestID) (domain.ChatRequest, error)
	AckChatResult(context.Context, string, domain.ChatRequestID) error
}

func AddCatalogCommands(root *cobra.Command, client CatalogClient, credentials CredentialStore) {
	root.AddCommand(&cobra.Command{
		Use: "list", Short: "List your meetings", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			token, err := credentials.Load()
			if err != nil {
				return err
			}
			items, err := client.ListMeetings(cmd.Context(), token.Token)
			if err != nil {
				return err
			}
			writer := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(writer, "ID\tCREATED_AT\tSTATUS\tSTAGE\tSUMMARY")
			for _, item := range items {
				summary := ""
				if item.Summary != nil {
					summary = *item.Summary
				}
				fmt.Fprintf(writer, "%d\t%s\t%s\t%s\t%s\n", item.Meeting.ID, item.Meeting.CreatedAt.Format(time.RFC3339), item.Status, item.Stage, summary)
			}
			return writer.Flush()
		},
	})
	root.AddCommand(meetingIDCommand("status", "Show processing status", credentials, func(cmd *cobra.Command, token string, meetingID int64) error {
		status, err := client.GetMeetingStatus(cmd.Context(), token, meetingID)
		if err != nil {
			return err
		}
		reason := ""
		if status.Status == domain.JobFailed && status.Reason != nil && *status.Reason != "" {
			reason = *status.Reason
		} else if status.ReasonCode != nil {
			reason = *status.ReasonCode
		}
		next := ""
		if status.NextAttemptAt != nil {
			next = status.NextAttemptAt.Format(time.RFC3339)
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "Meeting %d: %s/%s attempt=%d created_at=%s updated_at=%s reason=%s next=%s\n", meetingID, status.Status, status.Stage, status.Attempt, status.CreatedAt.Format(time.RFC3339), status.UpdatedAt.Format(time.RFC3339), reason, next)
		return err
	}))
	root.AddCommand(meetingIDCommand("get", "Print the meeting transcript", credentials, func(cmd *cobra.Command, token string, meetingID int64) error {
		transcription, err := client.GetTranscription(cmd.Context(), token, meetingID)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), transcription.Text)
		return err
	}))
	root.AddCommand(meetingIDCommand("summary", "Print the meeting summary", credentials, func(cmd *cobra.Command, token string, meetingID int64) error {
		summary, err := client.GetSummary(cmd.Context(), token, meetingID)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), summary.Text)
		return err
	}))
	root.AddCommand(&cobra.Command{
		Use: "find <query>", Short: "Search your meeting materials", Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			token, err := credentials.Load()
			if err != nil {
				return err
			}
			results, err := client.FindMeetings(cmd.Context(), token.Token, strings.Join(args, " "))
			if err != nil {
				return err
			}
			writer := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(writer, "MEETING_ID\tCREATED_AT\tSTATUS\tSNIPPET")
			for _, result := range results {
				fmt.Fprintf(writer, "%d\t%s\t%s\t%s\n", result.MeetingID, result.CreatedAt.Format(time.RFC3339), result.Status, result.Snippet)
			}
			return writer.Flush()
		},
	})
	chatCommand := &cobra.Command{
		Use: "chat <meetingID> <question>", Short: "Ask a question about a meeting", Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			meetingID, err := parseMeetingID(args[0])
			if err != nil {
				return err
			}
			token, err := credentials.Load()
			if err != nil {
				return err
			}
			request, err := client.SubmitQuestion(cmd.Context(), token.Token, meetingID, strings.Join(args[1:], " "))
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "request_id: %s\nwaiting answer\n", request.ID); err != nil {
				return err
			}
			return pollChatResult(cmd.Context(), client, token.Token, request.ID, cmd.OutOrStdout())
		},
	}
	chatCommand.AddCommand(&cobra.Command{
		Use: "result <uuid>", Short: "Resume waiting for a chat result", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			token, err := credentials.Load()
			if err != nil {
				return err
			}
			return pollChatResult(cmd.Context(), client, token.Token, domain.ChatRequestID(args[0]), cmd.OutOrStdout())
		},
	})
	root.AddCommand(chatCommand)
}

const chatPollInterval = 25 * time.Millisecond

func pollChatResult(ctx context.Context, client CatalogClient, token string, id domain.ChatRequestID, output io.Writer) error {
	for {
		request, err := client.ChatResult(ctx, token, id)
		if err != nil {
			var apiErr *restapi.APIError
			if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
				_, err := fmt.Fprintf(output, "information for chat request %s was deleted\n", id)
				return err
			}
			return err
		}
		switch request.Status {
		case domain.ChatCompleted:
			if _, err := fmt.Fprintln(output, request.Answer); err != nil {
				return err
			}
			return client.AckChatResult(ctx, token, id)
		case domain.ChatFailed:
			reason := "question answering failed"
			if request.ReasonCode != nil && *request.ReasonCode != "" {
				reason = *request.ReasonCode
			}
			if request.Reason != nil && *request.Reason != "" {
				reason = *request.Reason
			}
			if _, err := fmt.Fprintln(output, reason); err != nil {
				return err
			}
			return client.AckChatResult(ctx, token, id)
		case domain.ChatQueued, domain.ChatRunning, domain.ChatWaiting:
			timer := time.NewTimer(chatPollInterval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		default:
			return fmt.Errorf("unknown chat request status %q", request.Status)
		}
	}
}

type meetingCommandFunc func(*cobra.Command, string, int64) error

func meetingIDCommand(use, short string, credentials CredentialStore, run meetingCommandFunc) *cobra.Command {
	return &cobra.Command{
		Use: use + " <meetingID>", Short: short, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			meetingID, err := parseMeetingID(args[0])
			if err != nil {
				return err
			}
			stored, err := credentials.Load()
			if err != nil {
				return err
			}
			return run(cmd, stored.Token, meetingID)
		},
	}
}

func parseMeetingID(value string) (int64, error) {
	meetingID, err := strconv.ParseInt(value, 10, 64)
	if err != nil || meetingID <= 0 {
		return 0, fmt.Errorf("meeting ID must be a positive integer")
	}
	return meetingID, nil
}
