package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/aBITnav/csql/internal/cli"
)

func main() {
	root := cli.NewRootCmd(cli.Deps{})
	err := root.ExecuteContext(context.Background())
	if err == nil {
		return
	}

	var exitErr *cli.ExitError
	if errors.As(err, &exitErr) {
		if exitErr.Err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", exitErr.Err)
		}
		os.Exit(exitErr.Code)
	}

	fmt.Fprintf(os.Stderr, "Error: %v\n", err)
	os.Exit(1)
}
