package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/confighub/cub-server/internal/install"
)

var localOpts install.LocalOptions

var localCmd = &cobra.Command{
	Use:   "local",
	Short: "Run ConfigHub on this Mac as plain processes, without Docker or Kubernetes",
	Long: `Run a ConfigHub instance on this Mac as three ordinary processes: PostgreSQL,
the ConfigHub server, and a file server for the web UI. It needs no Docker, no
Kubernetes and no identity provider, and it ends with cub signed in.

It is for a first look at ConfigHub on a laptop, and runs on a Mac with Apple
silicon only. 'cub server install' is how to run ConfigHub in earnest, and the
way to run it everywhere else.

The first 'up' downloads the server and the web UI for the newest ConfigHub
release, and PostgreSQL, about 125 MB in all, into ~/.confighub/local. Later
runs download nothing.

Use of the ConfigHub server is conditioned on the ConfigHub Evaluation License
Agreement, which 'up' saves beside the instance.

SETTINGS
  ~/.confighub/local/server.env holds the server's configuration, ports
  included. The first 'up' writes it with defaults. After that it is yours to
  edit: later runs start the server with what it says and rewrite nothing. To
  start again from defaults, delete it.

Examples:
  cub server local up        start the instance and sign in
  cub server local open      open the web UI, signed in
  cub server local status    what is running, and where
  cub server local down      stop it; the data stays`,
}

var localUpCmd = &cobra.Command{
	Use:   "up",
	Short: "Download what is missing, start the instance and sign in",
	Long: `Start the local instance: PostgreSQL, the ConfigHub server and the web UI.

Whatever is not running is started, and whatever is running is left alone, so
running it again on a healthy instance changes nothing. An instance stays on
the ConfigHub version it started with until --upgrade or --version moves it.

Examples:
  cub server local up
  cub server local up --upgrade              move to the newest release
  cub server local up --version v0.11.25     run this version
  cub server local up --version v0.11.25 --server-archive server.tar.gz --ui-archive ui.tar.gz
                                             without reaching the registry`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := install.LocalUp(cmd.Context(), install.UI{Out: os.Stdout}, &localOpts); err != nil {
			fmt.Fprintf(os.Stderr, "\nNot started: %v\n", err)
			return install.ErrReported
		}
		return nil
	},
}

var localDownCmd = &cobra.Command{
	Use:   "down",
	Short: "Stop the instance; the data stays",
	Long: `Stop the web UI, the server and PostgreSQL. The database, the settings and the
downloads stay, and 'cub server local up' starts the same instance again.

With --purge the instance is deleted: its directory, with the database, the
settings and the downloads; the administrator key in cub's key store; and the
cub contexts that point at it.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := install.LocalDown(cmd.Context(), install.UI{Out: os.Stdout}, &localOpts); err != nil {
			fmt.Fprintf(os.Stderr, "\nFailed: %v\n", err)
			return install.ErrReported
		}
		return nil
	},
}

var localStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show what is running, on which ports, at which version",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return reported(install.LocalStatus(cmd.Context(), os.Stdout, &localOpts))
	},
}

var localOpenNoBrowser bool

var localOpenCmd = &cobra.Command{
	Use:   "open",
	Short: "Open the web UI in a browser, signed in",
	Long: `Open the local instance's web UI in a browser, signed in as the administrator
cub is signed in as. It runs 'cub auth browser-session' against the instance's
cub context, whichever context is current.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return reported(install.LocalOpen(cmd.Context(), &localOpts, localOpenNoBrowser))
	},
}

// localServeUI is the web UI's file server, which 'up' starts as a process of
// its own. Not for people to run.
var (
	localServeUIDir    string
	localServeUIPort   int
	localServeUIAPIURL string
)

var localServeUICmd = &cobra.Command{
	Use:    "serve-ui",
	Hidden: true,
	Args:   cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return reported(install.ServeLocalUI(cmd.Context(), localServeUIDir, localServeUIPort, localServeUIAPIURL))
	},
}

// reported prints an error the way the other commands of this plugin do, since
// the root command prints none itself.
func reported(err error) error {
	if err == nil {
		return nil
	}
	fmt.Fprintf(os.Stderr, "%v\n", err)
	return install.ErrReported
}

func init() {
	// For tests, which must not touch the instance of whoever runs them.
	localCmd.PersistentFlags().StringVar(&localOpts.Dir, "dir", "", "Directory holding the instance (default ~/.confighub/local)")
	_ = localCmd.PersistentFlags().MarkHidden("dir")

	f := localUpCmd.Flags()
	f.StringVar(&localOpts.Version, "version", "", "ConfigHub version to run, such as v0.11.25 (default: the version the instance is on, or the newest release for a new instance)")
	f.BoolVar(&localOpts.Upgrade, "upgrade", false, "Move an existing instance to the newest release")
	f.StringVar(&localOpts.ServerArchive, "server-archive", "", "Server archive to use instead of downloading one; needs --ui-archive and --version")
	f.StringVar(&localOpts.UIArchive, "ui-archive", "", "Web UI archive to use instead of downloading one")
	f.StringVar(&localOpts.PostgresDir, "postgres-dir", "", "PostgreSQL to use instead of downloading one: a directory with bin/postgres, bin/initdb and bin/pg_ctl")

	localDownCmd.Flags().BoolVar(&localOpts.Purge, "purge", false, "Also delete the database, the settings, the downloads, the administrator key and the instance's cub contexts")

	localOpenCmd.Flags().BoolVar(&localOpenNoBrowser, "no-browser", false, "Print the link instead of opening it")

	sf := localServeUICmd.Flags()
	sf.StringVar(&localServeUIDir, "dir", "", "")
	sf.IntVar(&localServeUIPort, "port", 0, "")
	sf.StringVar(&localServeUIAPIURL, "api-url", "", "")

	localCmd.AddCommand(localUpCmd, localDownCmd, localStatusCmd, localOpenCmd, localServeUICmd)
	rootCmd.AddCommand(localCmd)
}
