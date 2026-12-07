//go:build unix

package mmtbx

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_should_stop_the_scripts_children_too_when_a_run_times_out(t *testing.T) {
	// given: the script starts a child (as MolProbity starts Reduce and Probe) and runs over
	test := newRunnerTest(t, time.Second)
	childPIDFile := filepath.Join(t.TempDir(), "child.pid")
	t.Setenv("FAKE_CHILD_PID_FILE", childPIDFile)
	t.Setenv("FAKE_SLEEP", "30")

	// when
	started := time.Now()
	_, err := test.score(t, "")

	// then
	require.ErrorIs(t, err, ErrTimeout)
	assert.Less(t, time.Since(started), waitDelay, "no child kept the run's output open")
	pidText, err := os.ReadFile(childPIDFile)
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidText)))
	require.NoError(t, err)
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Logf("stop the script's child %d: %v", pid, err)
		}
	})
	assert.Eventually(t, func() bool {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	}, 5*time.Second, 50*time.Millisecond, "the script's child %d still runs", pid)
}
