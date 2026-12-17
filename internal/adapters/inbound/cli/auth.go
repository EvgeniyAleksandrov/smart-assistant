package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/credentialfile"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/app/auth"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

type AuthClient interface {
	Register(context.Context, string, string) (auth.Result, error)
	Login(context.Context, string, string) (auth.Result, error)
	Logout(context.Context, string) error
}

type CredentialStore interface {
	Load() (credentialfile.Credentials, error)
	Save(credentialfile.Credentials) error
	Delete() error
}

type PasswordReader interface {
	ReadPassword() (string, error)
}

type TerminalPasswordReader struct{}

func (TerminalPasswordReader) ReadPassword() (string, error) {
	if _, err := fmt.Fprint(os.Stderr, "Password: "); err != nil {
		return "", err
	}
	defer fmt.Fprintln(os.Stderr)
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		password, err := term.ReadPassword(fd)
		if err != nil {
			return "", fmt.Errorf("read password: %w", err)
		}
		return string(password), nil
	}
	password, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && len(password) == 0 {
		return "", fmt.Errorf("read password: %w", err)
	}
	return strings.TrimRight(password, "\r\n"), nil
}

func NewRootCommand(client AuthClient, credentials CredentialStore, passwords PasswordReader) *cobra.Command {
	root := &cobra.Command{
		Use:           "assistant",
		Short:         "Client for the smart meeting assistant",
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	authCommand := &cobra.Command{Use: "auth", Short: "Manage the current session"}
	authCommand.AddCommand(
		authSessionCommand("register", client.Register, credentials, passwords),
		authSessionCommand("login", client.Login, credentials, passwords),
		authLogoutCommand(client, credentials),
	)
	root.AddCommand(authCommand)
	return root
}

type authenticateFunc func(context.Context, string, string) (auth.Result, error)

func authSessionCommand(name string, authenticate authenticateFunc, credentials CredentialStore, passwords PasswordReader) *cobra.Command {
	return &cobra.Command{
		Use:   name + " <login>",
		Short: name + " a user session",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			password, err := passwords.ReadPassword()
			if err != nil {
				return err
			}
			result, err := authenticate(cmd.Context(), args[0], password)
			if err != nil {
				return err
			}
			if err := credentials.Save(credentialfile.Credentials{Token: result.Token, ExpiresAt: result.ExpiresAt}); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s user %s (ID %d)\n", name, result.User.Login, result.User.ID)
			return err
		},
	}
}

func authLogoutCommand(client AuthClient, credentials CredentialStore) *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Revoke the current session",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			stored, err := credentials.Load()
			if err != nil {
				return err
			}
			if err := client.Logout(cmd.Context(), stored.Token); err != nil {
				return err
			}
			if err := credentials.Delete(); err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), "Logged out")
			return err
		},
	}
}
