// Package mmtbx runs the Python scripts of the mmtbx job image (backend/mmtbx/scripts) one model
// at a time: each run is a subprocess with a time limit and an address-space cap, so one huge or
// stuck model fails alone, and its one JSON object is decoded strictly, so a script that changes
// its output without the Go side fails loudly.
package mmtbx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// exitMemoryLimit is the scripts' exit code when a run hit --memory-limit-mb.
	exitMemoryLimit = 3
	// stderrTail is how much of a failed run's stderr an error keeps.
	stderrTail = 2000
	// maxOutput bounds a script's stdout: one JSON object. model_rscc.py prints about 100 bytes
	// per residue, and for an Ensemble per residue of every member: the pilot's 67-member Ensemble
	// of 359 residues printed 2.2 MB. 64 MiB fits about 600,000 rows and leaves the Go process
	// well inside the pod's memory above the script's cap.
	maxOutput = 64 << 20
	// waitDelay is how long a run that timed out may take to close its output.
	waitDelay = 10 * time.Second
)

var (
	// ErrTimeout: the run took longer than Config.Timeout.
	ErrTimeout = errors.New("mmtbx: the run took longer than its time limit")
	// ErrMemoryLimit: the run needed more memory than Config.MemoryLimitMB.
	ErrMemoryLimit = errors.New("mmtbx: the run needed more memory than its limit")
	// ErrScript: the script failed, or printed something other than its one JSON object.
	ErrScript = errors.New("mmtbx: the script failed")
	// ErrVersion: the image's cctbx is not the pinned version.
	ErrVersion = errors.New("mmtbx: the image's cctbx is not the pinned version")
)

// Config says where the image's Python and scripts are, and the limits of one run.
type Config struct {
	// Python is the interpreter of the image's conda environment.
	Python string `mapstructure:"python"`
	// ScriptsDir holds the scripts (/app/mmtbx in the image).
	ScriptsDir string `mapstructure:"scripts_dir"`
	// Timeout bounds one run.
	Timeout time.Duration `mapstructure:"timeout"`
	// MemoryLimitMB caps one run's address space, in MiB.
	MemoryLimitMB int `mapstructure:"memory_limit_mb"`
	// CCTBXVersion is the pinned cctbx release (backend/mmtbx/environment.yml). The job refuses to
	// start on an image with another one, so every value records the same version.
	CCTBXVersion string `mapstructure:"cctbx_version"`
}

func (c Config) validate() error {
	switch {
	case strings.TrimSpace(c.Python) == "":
		return errors.New("python is required")
	case strings.TrimSpace(c.ScriptsDir) == "":
		return errors.New("scripts_dir is required")
	case c.Timeout <= 0:
		return errors.New("timeout must be positive")
	case c.MemoryLimitMB <= 0:
		return errors.New("memory_limit_mb must be positive")
	case strings.TrimSpace(c.CCTBXVersion) == "":
		return errors.New("cctbx_version is required")
	}
	return nil
}

// Runner runs the image's scripts.
type Runner struct {
	cfg Config
}

func NewRunner(cfg Config) (*Runner, error) {
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("mmtbx runner config: %w", err)
	}
	return &Runner{cfg: cfg}, nil
}

// SoftwareName is the program the image's scripts run: cctbx, pinned by Config.CCTBXVersion.
const SoftwareName = "cctbx"

// Software is the program a script ran.
type Software struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Script is the script that ran, by name, version and content hash.
type Script struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

// Identity is what a script's --version prints.
type Identity struct {
	Software Software `json:"software"`
	Script   Script   `json:"script"`
}

// checkPinned checks that the identity is complete (ErrScript) and that it names the pinned
// cctbx (ErrVersion).
func (identity Identity) checkPinned(pinnedVersion string) error {
	switch {
	case identity.Software.Name == "" || identity.Software.Version == "":
		return fmt.Errorf("no software name or version: %w", ErrScript)
	case identity.Script.Name == "" || identity.Script.Version == "" || identity.Script.SHA256 == "":
		return fmt.Errorf("no script name, version or SHA-256: %w", ErrScript)
	case identity.Software.Name != SoftwareName || identity.Software.Version != pinnedVersion:
		return fmt.Errorf("ran %s %s, pinned %s %s: %w",
			identity.Software.Name, identity.Software.Version, SoftwareName, pinnedVersion, ErrVersion)
	}
	return nil
}

// CheckVersion runs script's --version and checks that the image's cctbx is the pinned one.
func (r *Runner) CheckVersion(ctx context.Context, script string) (Identity, error) {
	output, err := r.run(ctx, "", script, "--version")
	if err != nil {
		return Identity{}, fmt.Errorf("run %s --version: %w", script, err)
	}
	var identity Identity
	if err := decodeStrict(output.stdout, &identity); err != nil {
		return Identity{}, fmt.Errorf("%s --version printed no identity: %w: %w", script, ErrScript, err)
	}
	if err := identity.checkPinned(r.cfg.CCTBXVersion); err != nil {
		return Identity{}, fmt.Errorf("%s --version: %w", script, err)
	}
	return identity, nil
}

// output is what a finished run printed, and the command line that ran, as run in its directory.
type output struct {
	stdout  []byte
	command string
}

// run runs a script in dir (its working directory) with args and returns its stdout. A run that
// times out, hits the memory cap or exits non-zero is an error that says which.
func (r *Runner) run(ctx context.Context, dir string, script string, args ...string) (output, error) {
	ctx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()
	scriptPath := filepath.Join(r.cfg.ScriptsDir, script)
	//nolint:gosec // the interpreter and script come from the job's config, the arguments from the job
	command := exec.CommandContext(ctx, r.cfg.Python, append([]string{scriptPath}, args...)...)
	command.Dir = dir
	stopWholeProcessGroup(command)
	// A killed run's children could keep its output open; stop waiting for them after this.
	command.WaitDelay = waitDelay
	var stdout, stderr bytes.Buffer
	command.Stdout = &limitedBuffer{buffer: &stdout, limit: maxOutput}
	command.Stderr = &tailBuffer{buffer: &stderr, limit: stderrTail}
	commandLine := strings.Join(append([]string{r.cfg.Python, scriptPath}, args...), " ")

	err := command.Run()
	if ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return output{}, fmt.Errorf("%s ran over %s: %w", commandLine, r.cfg.Timeout, ErrTimeout)
	}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return output{stdout: stdout.Bytes(), command: commandLine}, nil
	case errors.As(err, &exitErr) && exitErr.ExitCode() == exitMemoryLimit:
		return output{}, fmt.Errorf("%s needed more than %d MiB: %w", commandLine, r.cfg.MemoryLimitMB, ErrMemoryLimit)
	case errors.As(err, &exitErr):
		return output{}, fmt.Errorf("%s printed %q: %w: %w",
			commandLine, strings.TrimSpace(stderr.String()), ErrScript, exitErr)
	default:
		return output{}, fmt.Errorf("run %s: %w", commandLine, err)
	}
}

// memoryLimitArgs pass the runner's memory cap to a script.
func (r *Runner) memoryLimitArgs() []string {
	return []string{"--memory-limit-mb", strconv.Itoa(r.cfg.MemoryLimitMB)}
}

// decodeStrict decodes exactly one JSON object into target, refusing unknown fields.
func decodeStrict(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("output that is not the expected JSON object: %w", err)
	}
	if decoder.More() {
		return errors.New("more than one JSON value")
	}
	return nil
}

// limitedBuffer keeps at most limit bytes and fails the write after that, which stops the run.
type limitedBuffer struct {
	buffer *bytes.Buffer
	limit  int
}

func (b *limitedBuffer) Write(data []byte) (int, error) {
	if b.buffer.Len()+len(data) > b.limit {
		return 0, fmt.Errorf("the script printed more than %d bytes", b.limit)
	}
	written, err := b.buffer.Write(data)
	if err != nil {
		return written, fmt.Errorf("keep script output: %w", err)
	}
	return written, nil
}

// tailBuffer keeps the last limit bytes written to it.
type tailBuffer struct {
	buffer *bytes.Buffer
	limit  int
}

func (b *tailBuffer) Write(data []byte) (int, error) {
	if _, err := b.buffer.Write(data); err != nil {
		return 0, fmt.Errorf("keep script errors: %w", err)
	}
	if extra := b.buffer.Len() - b.limit; extra > 0 {
		b.buffer.Next(extra)
	}
	return len(data), nil
}
