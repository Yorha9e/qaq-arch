package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"time"
)

type globalOptions struct {
	configPath string
	timeout    time.Duration
	adminURL   string
	adminToken string
	caFile     string
	certFile   string
	keyFile    string
	serverName string
}

func parseArgs(args []string) (globalOptions, []string, error) {
	var options globalOptions
	flags := flag.NewFlagSet("qaqctl", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&options.configPath, "config", "deploy/config.example.toml", "path to TOML configuration")
	flags.DurationVar(&options.timeout, "timeout", 5*time.Second, "overall command timeout")
	flags.StringVar(&options.adminURL, "admin-url", "", "admin API base URL (defaults to the configured qaqd admin listener)")
	flags.StringVar(&options.adminToken, "admin-token", os.Getenv("QAQ_ADMIN_TOKEN"), "admin API bearer token (defaults to QAQ_ADMIN_TOKEN)")
	flags.StringVar(&options.caFile, "ca", "", "CA certificate override for gRPC clients")
	flags.StringVar(&options.certFile, "cert", "", "client certificate override for gRPC clients")
	flags.StringVar(&options.keyFile, "key", "", "client private key override for gRPC clients")
	flags.StringVar(&options.serverName, "server-name", "", "gRPC TLS server name override")
	if err := flags.Parse(args); err != nil {
		return globalOptions{}, nil, err
	}
	if flags.NArg() == 0 {
		return globalOptions{}, nil, fmt.Errorf("command is required")
	}
	if options.timeout <= 0 {
		return globalOptions{}, nil, fmt.Errorf("timeout must be positive")
	}
	return options, flags.Args(), nil
}

func newFlagSet(name string) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	return flags
}

func rejectPositionalArgs(flags *flag.FlagSet) error {
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %v", flags.Args())
	}
	return nil
}
