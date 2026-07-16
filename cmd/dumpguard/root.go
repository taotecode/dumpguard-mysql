package main

import (
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	appconfig "github.com/taotecode/dumpguard-mysql/internal/config"
	"github.com/taotecode/dumpguard-mysql/internal/runner"
	versioninfo "github.com/taotecode/dumpguard-mysql/internal/version"
)

// Config injects process boundaries used by the command tree and its tests.
type Config struct {
	In        io.Reader
	Out       io.Writer
	Err       io.Writer
	BuildInfo versioninfo.BuildInfo

	LoadConfig   func(string) (appconfig.Config, error)
	LookupEnv    func(string) (string, bool)
	LookPath     func(string) (string, error)
	Getwd        func() (string, error)
	IsTerminal   func() bool
	ReadPassword func() ([]byte, error)
	Runner       runner.Executor
	Now          func() time.Time
	NewServices  func(appconfig.Config, runner.Executor, string) services
}

type globalOptions struct {
	configPath        string
	json              bool
	dryRun            bool
	yes               bool
	timeout           time.Duration
	verbose           bool
	defaultsExtraFile string
}

type application struct {
	config  Config
	options globalOptions
}

// NewRoot returns the public dumpguard Cobra command tree.
func NewRoot(configuration Config) *cobra.Command {
	app := &application{config: normalizeConfig(configuration)}
	root := &cobra.Command{
		Use:           "dumpguard",
		Short:         "Secure MySQL backup and point-in-time recovery",
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			return command.Help()
		},
		PersistentPreRunE: func(_ *cobra.Command, _ []string) error {
			if app.options.timeout < 0 {
				return newUsageError("timeout must not be negative")
			}
			return nil
		},
	}
	root.SetIn(app.config.In)
	root.SetOut(app.config.Out)
	root.SetErr(app.config.Err)
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return newUsageError(err.Error())
	})

	flags := root.PersistentFlags()
	flags.StringVar(&app.options.configPath, "config", "dumpguard.yaml", "YAML configuration file")
	flags.BoolVar(&app.options.json, "json", false, "write machine-readable JSON")
	flags.BoolVar(&app.options.dryRun, "dry-run", false, "validate without changing databases or archives")
	flags.BoolVar(&app.options.yes, "yes", false, "confirm destructive operations")
	flags.DurationVar(&app.options.timeout, "timeout", 0, "timeout for each external command")
	flags.BoolVar(&app.options.verbose, "verbose", false, "enable diagnostic output")
	flags.StringVar(&app.options.defaultsExtraFile, "defaults-extra-file", "", "protected MySQL option file")

	root.AddCommand(
		app.newConfigCommand(),
		app.newBackupCommand(),
		app.newListCommand(),
		app.newVerifyCommand(),
		app.newRestoreCommand(),
		app.newPITRCommand(),
		app.newVersionCommand(),
	)
	return root
}

func normalizeConfig(configuration Config) Config {
	if configuration.In == nil {
		configuration.In = os.Stdin
	}
	if configuration.Out == nil {
		configuration.Out = os.Stdout
	}
	if configuration.Err == nil {
		configuration.Err = os.Stderr
	}
	if configuration.LoadConfig == nil {
		configuration.LoadConfig = appconfig.Load
	}
	if configuration.LookupEnv == nil {
		configuration.LookupEnv = os.LookupEnv
	}
	if configuration.LookPath == nil {
		configuration.LookPath = exec.LookPath
	}
	if configuration.Getwd == nil {
		configuration.Getwd = os.Getwd
	}
	if configuration.IsTerminal == nil {
		configuration.IsTerminal = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }
	}
	if configuration.ReadPassword == nil {
		configuration.ReadPassword = func() ([]byte, error) { return term.ReadPassword(int(os.Stdin.Fd())) }
	}
	if configuration.Runner == nil {
		configuration.Runner = runner.New()
	}
	if configuration.Now == nil {
		configuration.Now = time.Now
	}
	if configuration.NewServices == nil {
		configuration.NewServices = newServices
	}
	if configuration.BuildInfo.Version == "" {
		configuration.BuildInfo = versioninfo.Info("dev", "unknown", "unknown")
	}
	return configuration
}
