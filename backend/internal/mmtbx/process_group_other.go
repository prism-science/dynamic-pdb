//go:build !unix

package mmtbx

import "os/exec"

// stopWholeProcessGroup leaves the command's default cancel (kill the script only): the job runs
// in the Linux image, where process_group_unix.go also stops the script's children.
func stopWholeProcessGroup(*exec.Cmd) {}
