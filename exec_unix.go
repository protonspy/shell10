//go:build !windows

package main

import "syscall"

// run replaces the shell10 process with the agent, so signals, the TTY and
// the exit code belong to the agent directly.
func run(path string, args []string, env []string) (int, error) {
	argv := append([]string{path}, args...)
	return 0, syscall.Exec(path, argv, env)
}
