package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/inbound/cli"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/credentialfile"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/restapi"
	"github.com/EvgeniyAleksandrov/smart-assistant/internal/adapters/outbound/uploadstate"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	apiURL := os.Getenv("ASSISTANT_API_URL")
	if apiURL == "" {
		apiURL = "http://127.0.0.1:8080"
	}
	credentialsPath := os.Getenv("ASSISTANT_CREDENTIALS_FILE")
	if credentialsPath == "" {
		configDirectory, err := os.UserConfigDir()
		if err != nil {
			return fmt.Errorf("locate user configuration: %w", err)
		}
		credentialsPath = filepath.Join(configDirectory, "smart-assistant", "credentials.json")
	}
	client, err := restapi.NewClient(apiURL, nil)
	if err != nil {
		return err
	}
	uploadStatePath := os.Getenv("ASSISTANT_UPLOAD_STATE_FILE")
	if uploadStatePath == "" {
		configDirectory, err := os.UserConfigDir()
		if err != nil {
			return fmt.Errorf("locate user configuration: %w", err)
		}
		uploadStatePath = filepath.Join(configDirectory, "smart-assistant", "upload.json")
	}
	command := cli.NewRootCommand(client, credentialfile.NewStore(credentialsPath), cli.TerminalPasswordReader{})
	cli.AddUploadCommands(command, client, credentialfile.NewStore(credentialsPath), uploadstate.NewStore(uploadStatePath))
	cli.AddCatalogCommands(command, client, credentialfile.NewStore(credentialsPath))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return command.ExecuteContext(ctx)
}
