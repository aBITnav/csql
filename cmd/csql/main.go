package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/aBITnav/csql/internal/agent"
	"github.com/aBITnav/csql/internal/cli"
)

func main() {
	root := cli.NewRootCmd(cli.Deps{})
	err := root.ExecuteContext(context.Background())
	if err == nil {
		return
	}

	code := 1
	var exitErr *cli.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.Code
		if exitErr.Err != nil {
			err = exitErr.Err
		} else {
			os.Exit(code)
		}
	}

	if slices.Contains(os.Args[1:], "--agent") {
		_ = agent.WriteEnvelope(os.Stdout, agent.ClassifyError("csql", code, err), 0)
		os.Exit(code)
	}

	fmt.Fprintf(os.Stderr, "Error: %v\n", err)
	os.Exit(code)
}
