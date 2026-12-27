// Command seerrmcp serves Seerr media requests as MCP tools over stateless HTTP.
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/justinswe/seerrmcp/internal/server"
	"github.com/justinswe/std/app"
	"github.com/justinswe/std/errors"
	"github.com/spf13/cobra"
	"go.uber.org/zap"
)

// shutdownTimeout bounds the graceful stop of the HTTP server.
const shutdownTimeout = 5 * time.Second

// version is set by the linker from the version in MODULE.bazel.
var version = "development"

func main() {
	if err := app.RunCobraCommand(context.Background(), newRootCommand()); err != nil {
		os.Exit(1)
	}
}

// newRootCommand declares the operator configuration and starts the server.
func newRootCommand() *cobra.Command {
	opts := server.Options{Version: version}
	var addr string
	command := &cobra.Command{
		Use:   "seerrmcp",
		Short: "Serves Seerr media requests as MCP tools over stateless HTTP",
		RunE: func(cmd *cobra.Command, _ []string) error {
			handler, err := server.NewHandler(opts)
			if err != nil {
				return err
			}
			return serve(cmd.Context(), addr, handler)
		},
	}
	flags := command.Flags()
	flags.StringVar(&addr, "addr", ":8080", "TCP address the HTTP server listens on")
	flags.StringVar(&opts.AuthToken, "mcp-auth-token", "", "Bearer token every MCP request must present, at least 32 characters; required")
	flags.StringVar(&opts.SeerrURL, "seerr-url", "", "Address of Seerr, such as http://seerr:5055; required")
	flags.StringVar(&opts.SeerrAPIKey, "seerr-api-key", "", "API key from the Seerr settings; required")
	flags.IntVar(&opts.SeerrUserID, "seerr-user-id", 0, "Seerr user the tools act as, whose permissions limit them; required")

	command.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Prints the build version",
		Run:   func(cmd *cobra.Command, _ []string) { fmt.Fprintln(cmd.OutOrStdout(), version) },
	})
	return command
}

// serve runs the HTTP server until ctx is canceled, then stops it gracefully.
func serve(ctx context.Context, addr string, handler http.Handler) error {
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	served := make(chan error, 1)
	go func() { served <- srv.ListenAndServe() }()
	zap.L().Info("Serving MCP over stateless HTTP", zap.String("addr", addr), zap.String("version", version))

	select {
	case err := <-served:
		return errors.Wrap(err, "serve HTTP")
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return errors.Wrap(srv.Shutdown(shutdownCtx), "shut down HTTP server")
}
