package modelcomputation

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	revisions "dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/models"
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
	// removal is what a write, no-value or failed verdict removes from the model (RemoveStale).
	removal *removal
}

// removal is the calculator's own values from other files than the model's that a verdict leaves
// without a new value: the job removes them in the model's new revision.
type removal struct {
	// summary is the verdict's part of the revision's change summary: "Removed …".
	summary string
	metrics []revisions.RemovedMetric
}

// Stale is a value the model's active revision holds that the calculator made from other files
// than the revision's: a value that describes other coordinates or data.
type Stale struct {
	Key models.MetricKey
	// MetricID is the held metric.
	MetricID uuid.UUID
	// Name names the value in the change summary, such as "MolProbity score".
	Name string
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

// RemoveStale is the verdict that also removes each of stale the verdict gives no new value for,
// so a model never shows a value next to files it was not computed from: the job removes them in
// the model's new revision, with whatever the model's calculators write, and then records the
// verdict. Only a write, no-value or failed verdict ends a row without a new value for a key; any
// other verdict is returned as it is, since its row is current (already_current) or is scored
// again (retry, defer, stopped).
func (v Verdict) RemoveStale(stale []Stale) Verdict {
	switch v.kind {
	case verdictWrite, verdictNoValue, verdictFailed:
	case verdictDone, verdictCurrent, verdictRetry, verdictDefer, verdictStopped, verdictSuperseded:
		return v
	default:
		panic(fmt.Sprintf("unknown verdict %q", v.kind))
	}
	var names []string
	var metrics []revisions.RemovedMetric
	for _, value := range stale {
		if v.kind == verdictWrite && slices.ContainsFunc(v.values.Metrics, func(metric revisions.ComputedMetric) bool {
			return metric.Key == value.Key
		}) {
			continue
		}
		names = append(names, value.Name)
		metrics = append(metrics, revisions.RemovedMetric{Key: value.Key, ID: value.MetricID})
	}
	if len(metrics) == 0 {
		return v
	}
	why := v.reason
	if v.kind == verdictWrite {
		why = v.values.Detail
	}
	summary := "Removed " + strings.Join(names, " and ") + " computed from earlier files"
	if why != "" {
		summary += " (no value from the current ones: " + why + ")"
	}
	v.removal = &removal{summary: summary, metrics: metrics}
	return v
}

// withRevision is the verdict recorded with revisionID, the model's revision it holds for: the
// one the job wrote with the verdict's values or removals, or wrote from the revision the verdict
// was made on.
func (v Verdict) withRevision(revisionID uuid.UUID) Verdict {
	v.revisionID = revisionID
	return v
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
