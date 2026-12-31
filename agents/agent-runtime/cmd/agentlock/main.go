// Command agentlock updates agents/versions.lock.json after an agent folder
// changed. It refuses a changed agent whose version was not raised.
//
//	go run ./cmd/agentlock      (from agent-runtime/)
package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	agentdefs "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/agents"
)

func main() {
	if err := run(filepath.Join("agents", agentdefs.LockFile)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(path string) error {
	lock := agentdefs.Lock{}
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if lock, err = agentdefs.ParseLock(data); err != nil {
			return err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	defs, err := agentdefs.All()
	if err != nil {
		return err
	}
	next, err := lock.Next(defs)
	if err != nil {
		return err
	}
	out, err := next.Encode()
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o644)
}
