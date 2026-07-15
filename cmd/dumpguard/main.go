package main

import (
	"fmt"
	"os"

	versioninfo "github.com/taotecode/dumpguard-mysql/internal/version"
)

var (
	buildVersion = "dev"
	buildCommit  = "unknown"
	buildDate    = "unknown"
)

func main() {
	info := versioninfo.Info(buildVersion, buildCommit, buildDate)
	if _, err := fmt.Fprintf(
		os.Stdout,
		"dumpguard %s (commit %s, built %s)\n",
		info.Version,
		info.Commit,
		info.BuildDate,
	); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "dumpguard: %v\n", err)
		os.Exit(1)
	}
}
