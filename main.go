package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"dbmcp/connect"
	"dbmcp/server"
	"dbmcp/spec"

	mcpserver "github.com/mark3labs/mcp-go/server"
)

func main() {
	specPath := flag.String("spec", "", "Path to the YAML or JSON spec file (defaults to DBMCP_SPEC or spec.yaml)")
	specDir := flag.String("spec-dir", "", "Directory of team spec files, one team per file (defaults to DBMCP_SPEC_DIR)")
	flag.Parse()

	loaded, err := spec.LoadConfig(*specPath, *specDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading spec: %v\n", err)
		os.Exit(1)
	}
	for _, skipped := range loaded.FileErrors {
		fmt.Fprintf(os.Stderr, "warning: skipped spec file %s: %s\n", skipped.File, skipped.Error)
	}
	cfg := loaded.Spec

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	registry, err := connect.NewRegistry(ctx, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error initializing connections: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		if err := registry.Close(context.Background()); err != nil {
			log.Printf("error closing connections: %v", err)
		}
	}()

	mcp := server.NewMCPServer(&server.App{
		Spec:       cfg,
		Registry:   registry,
		SpecDir:    loaded.Dir,
		FileErrors: loaded.FileErrors,
	})
	fmt.Fprintf(os.Stderr, "Starting %s (%s) in %s mode with %d connection(s)...\n",
		cfg.Server.Name, cfg.Server.Version, cfg.Server.ServeMode, len(registry.List()))

	if err := serve(mcp, cfg); err != nil {
		log.Fatalf("Server error: %v", err)
	}
}

func serve(s *mcpserver.MCPServer, cfg *spec.Spec) error {
	address := fmt.Sprintf("127.0.0.1:%d", cfg.Server.Port)
	switch strings.ToLower(cfg.Server.ServeMode) {
	case "stdio":
		return mcpserver.ServeStdio(s)
	case "http":
		fmt.Fprintf(os.Stderr, "Listening on http://%s\n", address)
		return mcpserver.NewStreamableHTTPServer(s).Start(address)
	case "sse":
		fmt.Fprintf(os.Stderr, "Listening on http://%s\n", address)
		return mcpserver.NewSSEServer(s).Start(address)
	default:
		return fmt.Errorf("invalid serve_mode %q", cfg.Server.ServeMode)
	}
}
