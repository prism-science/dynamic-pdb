package modelcomputation

import (
	"time"

	"github.com/google/uuid"
)

// The reasons a model gets no value, common to every kind, before its script runs. A kind's own
// reasons, and its script's, complete the list the job's summary counts by.
const (
	ReasonEntryNotActive        = "entry_not_active"
	ReasonModelNotActive        = "model_not_active"
	ReasonNoModelFile           = "no_model_file"
	ReasonModelFileNotStored    = "model_file_not_stored"
	ReasonModelFileNotStructure = "model_file_not_a_structure"
)

// The reasons a computation failed, or is retried.
const (
	ReasonTimeout       = "timeout"
	ReasonMemoryLimit   = "memory_limit"
	ReasonScriptError   = "script_error"
	ReasonDownload      = "download_failed"
	ReasonUpload        = "upload_failed"
	ReasonWrite         = "write_failed"
	ReasonChangedWhile  = "changed_while_scored"
	ReasonInputUnlinked = "input_not_linked"
)

// verdictKind is what one claimed model came to, and so how its row is recorded.
type verdictKind string

const (
	verdictDone verdictKind = "done"
	// verdictCurrent: the model got its values while its row waited (an edit under review was
	// approved, another claim wrote them); the row is done with the active revision, nothing is
	// written.
	verdictCurrent verdictKind = "already_current"
	verdictNoValue verdictKind = "no_value"
	verdictFailed  verdictKind = "failed"
	// verdictRetry: a failure a retry may change; the row is failed after MaxAttempts.
	verdictRetry verdictKind = "retry"
	// verdictDefer: the model waits for something else; the claim is not an attempt.
	verdictDefer verdictKind = "deferred"
	// verdictStopped: the run ended during the model; the claim lapses with its lease.
	verdictStopped verdictKind = "stopped"
	// verdictSuperseded: the row was reset or claimed again while this run scored it; the newer
	// claim records the row, and this run's verdict is dropped.
	verdictSuperseded verdictKind = "superseded"
	// verdictWrite: the computation has values to write; the job writes them and records what came
	// of the write instead.
	verdictWrite verdictKind = "write"
)

// Verdict is what came of one claimed model: the job records it in the model's row.
type Verdict struct {
	kind   verdictKind
	reason string
	detail string
	// revisionID is the written revision (done), or the active one (already current).
	revisionID uuid.UUID
	// wait is how long a deferred row waits.
	wait time.Duration
	// values are what a write verdict writes.
	values *Values
}

// WriteValues: the computation computed values; the job writes them in the model's new revision.
func WriteValues(values Values) Verdict {
	return Verdict{kind: verdictWrite, values: &values}
}

// done: the job wrote revisionID with the computation's values. detail may say which values the
// model cannot have.
func done(revisionID uuid.UUID, detail string) Verdict {
	return Verdict{kind: verdictDone, revisionID: revisionID, detail: detail}
}

// Current: the model's active revision revisionID already has the values; nothing is written.
func Current(revisionID uuid.UUID, detail string) Verdict {
	return Verdict{kind: verdictCurrent, revisionID: revisionID, detail: detail}
}

// NoValue: the model's files cannot give a value; a rerun on the same file gives the same answer.
func NoValue(reason string, detail string) Verdict {
	return Verdict{kind: verdictNoValue, reason: reason, detail: detail}
}

// Failed: the computation failed in a way a retry would repeat.
func Failed(reason string, err error) Verdict {
	return Verdict{kind: verdictFailed, reason: reason, detail: err.Error()}
}

// Retry: the computation failed in a way a retry may change.
func Retry(reason string, err error) Verdict {
	return Verdict{kind: verdictRetry, reason: reason, detail: err.Error()}
}

// Defer: the model waits wait for something else, such as a review or the checksum job.
func Defer(wait time.Duration, detail string) Verdict {
	return Verdict{kind: verdictDefer, wait: wait, detail: detail}
}

// Stopped: the run ended during the model.
func Stopped() Verdict {
	return Verdict{kind: verdictStopped}
}

// summaryKey is how the run's summary counts a verdict: by kind, and by reason when it has one.
func (v Verdict) summaryKey() string {
	return statusKey(string(v.kind), v.reason)
}

// statusKey is "status:reason", or the status alone when there is no reason.
func statusKey(status string, reason string) string {
	if reason == "" {
		return status
	}
	return status + ":" + reason
}
