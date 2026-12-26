package main

import (
	"context"
	"flag"
	"fmt"
	"runtime"
	"runtime/debug"
)

// version says which Panama this is. Go works it out from the repository when
// it builds the program: a tag, or else the time and name of the last commit.
// It ends in "+dirty" if there were changes that nobody had committed.
func version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "unknown" // such as when it was not built from a repository
}

func sayVersion(_ context.Context, args []string) error {
	if _, err := parse(flag.NewFlagSet("version", flag.ExitOnError), args, 0); err != nil {
		return err
	}
	fmt.Printf("panama %s (%s, %s/%s)\n", version(), runtime.Version(), runtime.GOOS, runtime.GOARCH)
	return nil
}
