package version

// BuildInfo describes the version metadata embedded in the executable.
type BuildInfo struct {
	Version   string
	Commit    string
	BuildDate string
}

// Info returns build metadata as a value suitable for CLI output.
func Info(version, commit, buildDate string) BuildInfo {
	return BuildInfo{
		Version:   version,
		Commit:    commit,
		BuildDate: buildDate,
	}
}
