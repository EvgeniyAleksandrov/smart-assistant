package httpserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"go.uber.org/zap"
)

type Server struct {
	server          *http.Server
	shutdownTimeout time.Duration
	logger          *zap.Logger
}

func New(address string, handler http.Handler, readHeaderTimeout, shutdownTimeout time.Duration, logger *zap.Logger) *Server {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &Server{
		server: &http.Server{
			Addr:              address,
			Handler:           handler,
			ReadHeaderTimeout: readHeaderTimeout,
		},
		shutdownTimeout: shutdownTimeout,
		logger:          logger,
	}
}

func (s *Server) Run(ctx context.Context) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", s.server.Addr)
	if err != nil {
		s.logger.Error("HTTP server listen failed",
			zap.String("address", s.server.Addr),
			zap.String("reason_code", "listen_failed"),
		)
		return fmt.Errorf("listen on %s: %w", s.server.Addr, err)
	}
	return s.Serve(ctx, listener)
}

func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	errCh := make(chan error, 1)
	go func() {
		errCh <- s.server.Serve(listener)
	}()
	s.logger.Info("HTTP server started", zap.String("address", listener.Addr().String()))

	select {
	case err := <-errCh:
		serveErr := normalizeServeError(err)
		if serveErr != nil {
			s.logger.Error("HTTP server failed", zap.String("reason_code", "serve_failed"))
		}
		return serveErr
	case <-ctx.Done():
	}

	s.logger.Info("HTTP server shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.shutdownTimeout)
	defer cancel()
	if err := s.server.Shutdown(shutdownCtx); err != nil {
		s.logger.Error("HTTP server shutdown failed", zap.String("reason_code", "shutdown_failed"))
		closeErr := s.server.Close()
		<-errCh
		return errors.Join(fmt.Errorf("shutdown HTTP server: %w", err), closeErr)
	}
	serveErr := normalizeServeError(<-errCh)
	if serveErr != nil {
		s.logger.Error("HTTP server failed", zap.String("reason_code", "serve_failed"))
		return serveErr
	}
	s.logger.Info("HTTP server stopped")
	return nil
}

func normalizeServeError(err error) error {
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return fmt.Errorf("serve HTTP: %w", err)
}
