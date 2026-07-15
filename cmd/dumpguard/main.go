package main

import (
	"fmt"
	"io"
	"os"

	versioninfo "github.com/taotecode/dumpguard-mysql/internal/version"
)

var (
	buildVersion = "dev"
	buildCommit  = "unknown"
	buildDate    = "unknown"
)

func main() {
	os.Exit(execute(os.Stdout, os.Stderr, buildVersion, buildCommit, buildDate))
}

func execute(stdout, stderr io.Writer, version, commit, date string) int {
	info := versioninfo.Info(version, commit, date)
	if _, err := fmt.Fprintf(
		stdout,
		"dumpguard %s (commit %s, built %s)\n",
		info.Version,
		info.Commit,
		info.BuildDate,
	); err != nil {
		_, _ = fmt.Fprintf(stderr, "dumpguard: %v\n", err)
		return 1
	}

	return 0
}
