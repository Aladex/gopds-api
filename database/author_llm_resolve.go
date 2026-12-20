package database

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopds-api/internal/authornorm"
	"gopds-api/models"

	"github.com/go-pg/pg/v10"
)

// The resolve run's storage (design K, phase 6, migration 34): its start
// with the registration of the pairs the eval report passed, its review
// jobs, the application of its confirmed verdicts to the credits, the LLM
// outcome the local stream reuses for a credit that joins later, and its
// report.

// ErrAuthorLLMNoEvidence marks a resolve start without a completed full eval
// of the configuration whose report registers a stratum.
var ErrAuthorLLMNoEvidence = errors.New("database: no eval report registers a stratum of this configuration")

// ErrAuthorLLMEvidenceChanged refuses a resolve start whose plan was built
// from an eval report that is no longer the configuration's latest: a
// recomputation published another version in between. Nothing is written;
// a new start plans from the latest version.
var ErrAuthorLLMEvidenceChanged = errors.New("database: the eval report changed while the resolve start was planned")

// TestHookResolveStartLocked is called, when set, inside a resolve start's
// transaction right after it took the claim lock: a test seam to race a
// recomputation against it.
var TestHookResolveStartLocked func()

// AuthorLLMResolveStratum is how a resolve run asks and accepts one stratum,
// as its eval report decided: the arm and the items per request the pair is
// asked with, the tiers an agreed answer may have, whether arm A passed at
// that batch size too and on which tiers (an answer given without the
// excerpt is arm A's and must pass arm A's own gate), and the registered pair
// (the local class and the script).
type AuthorLLMResolveStratum struct {
	Class           string   `json:"class"`
	Script          string   `json:"script"`
	Arm             string   `json:"arm"`
	ItemsPerRequest int      `json:"items_per_request"`
	Tiers           []string `json:"tiers"`
	ArmAPassed      bool     `json:"arm_a_passed"`
	ArmATiers       []string `json:"arm_a_tiers"`
	// ReportID and ReportSHA256 are the eval report the stratum's plan comes
	// from, which its registration cites: the latest report that measured
	// it. Zero in a run planned before strata had their own evidence: the
	// run's ReportID is theirs.
	ReportID     int64  `json:"report_id,omitempty"`
	ReportSHA256 string `json:"report_sha256,omitempty"`
}

// AuthorLLMResolveSettings are a resolve run's settings: the eval report it
// rests on, the plan of every registered stratum, and the passed strata no
// pair can be registered for (no script of their own).
type AuthorLLMResolveSettings struct {
	ReportID       int64                              `json:"report_id"`
	ReportSHA256   string                             `json:"report_sha256"`
	Strata         map[string]AuthorLLMResolveStratum `json:"strata"`
	NotRegistrable []string                           `json:"not_registrable"`
	// Sources are every eval report a resolve run was planned from, newest
	// first: the start refuses when that set changed under it.
	Sources []AuthorLLMResolveSource `json:"sources,omitempty"`
	// Stale are passed strata of an older report whose participants' model
	// ids are not the newest report's: that measurement is of other models,
	// so they are not planned.
	Stale []string `json:"stale,omitempty"`
	// NotPassed are the swap strata the swap eval measured and did not pass
	// (swap.latn has too few candidates to reach the gate): reported, never
	// registered.
	NotPassed []string `json:"not_passed,omitempty"`
}

// AuthorLLMEvalEvidence is the latest completed eval a production run of a
// configuration rests on: its report and what it learned of the participants.
type AuthorLLMEvalEvidence struct {
	RunID          int64           `pg:"run_id"`
	ReportID       int64           `pg:"report_id"`
	ReportSHA256   []byte          `pg:"report_sha256"`
	Report         json.RawMessage `pg:"report"`
	ExpectedModels json.RawMessage `pg:"expected_models"`
	Reference      json.RawMessage `pg:"reference"`
}

// LatestAuthorLLMResolveEval reads the latest completed full or stage eval run
// of the configuration with its latest report version; nil when there is
// none. A resolve run rests on all of them (AuthorLLMResolveEvals): this one
// is the newest.
func LatestAuthorLLMResolveEval(ctx context.Context, db pg.DBI, version string) (*AuthorLLMEvalEvidence, error) {
	return latestAuthorLLMEval(ctx, db, version, resolveEvalModes()...)
}

// LatestAuthorLLMSwapEval reads the latest completed eval run of mode swap of
// the configuration — the measurement of the swap strata a swap run rests on
// — with its latest report version; nil when there is none.
func LatestAuthorLLMSwapEval(ctx context.Context, db pg.DBI, version string) (*AuthorLLMEvalEvidence, error) {
	return latestAuthorLLMEval(ctx, db, version, models.AuthorLLMEvalModeSwap)
}

// AuthorLLMResolveSource is one eval report a resolve run's plan was built
// from.
type AuthorLLMResolveSource struct {
	ReportID     int64  `json:"report_id"`
	ReportSHA256 string `json:"report_sha256"`
}

// AuthorLLMResolveEvals reads every completed full or stage eval run of the
// configuration, newest first, each with its latest report version and its
// effective participants (withRelearns). A resolve run plans each stratum
// from the newest of them that measured it.
func AuthorLLMResolveEvals(ctx context.Context, db pg.DBI, version string) ([]AuthorLLMEvalEvidence, error) {
	var evs []AuthorLLMEvalEvidence
	if _, err := db.QueryContext(ctx, &evs, `
		SELECT r.id AS run_id, e.id AS report_id, e.report_sha256, e.report::text AS report, r.expected_models,
			r.reference
		FROM author_llm_run r
		JOIN LATERAL (SELECT id, report_sha256, report FROM author_llm_eval_report
			WHERE run_id = r.id ORDER BY version DESC LIMIT 1) e ON true
		WHERE r.config_version = ?0 AND r.kind = 'eval' AND r.mode IN (?1) AND r.status = 'completed'
		ORDER BY r.finished_at DESC, r.id DESC`, version, pg.In(resolveEvalModes())); err != nil {
		return nil, fmt.Errorf("reading the eval reports: %w", err)
	}
	for i := range evs {
		if err := evs[i].withRelearns(ctx, db); err != nil {
			return nil, err
		}
	}
	return evs, nil
}

// resolveEvalModes are the eval modes a resolve run rests on.
func resolveEvalModes() []string {
	return append([]string{models.AuthorLLMEvalModeFull}, models.AuthorLLMEvalStageModes()...)
}

// ResolveSources are the sources of evs, in their order.
func ResolveSources(evs []AuthorLLMEvalEvidence) []AuthorLLMResolveSource {
	out := make([]AuthorLLMResolveSource, 0, len(evs))
	for i := range evs {
		out = append(out, AuthorLLMResolveSource{ReportID: evs[i].ReportID,
			ReportSHA256: hex.EncodeToString(evs[i].ReportSHA256)})
	}
	return out
}

// LatestAuthorLLMEvidence is the evidence a production run of kind rests on:
// the latest full or stage eval for a resolve run, the latest swap eval for a
// swap run.
func LatestAuthorLLMEvidence(ctx context.Context, db pg.DBI, version string, kind models.AuthorLLMRunKind) (*AuthorLLMEvalEvidence, error) {
	if kind == models.AuthorLLMRunSwap {
		return LatestAuthorLLMSwapEval(ctx, db, version)
	}
	return LatestAuthorLLMResolveEval(ctx, db, version)
}

func latestAuthorLLMEval(ctx context.Context, db pg.DBI, version string, modes ...string) (*AuthorLLMEvalEvidence, error) {
	var ev AuthorLLMEvalEvidence
	_, err := db.QueryOneContext(ctx, &ev, `
		SELECT r.id AS run_id, e.id AS report_id, e.report_sha256, e.report::text AS report, r.expected_models,
			r.reference
		FROM author_llm_run r
		JOIN LATERAL (SELECT id, report_sha256, report FROM author_llm_eval_report
			WHERE run_id = r.id ORDER BY version DESC LIMIT 1) e ON true
		WHERE r.config_version = ?0 AND r.kind = 'eval' AND r.mode IN (?1) AND r.status = 'completed'
		ORDER BY r.finished_at DESC, r.id DESC
		LIMIT 1`, version, pg.In(modes))
	if errors.Is(err, pg.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the latest eval: %w", err)
	}
	if relearnErr := ev.withRelearns(ctx, db); relearnErr != nil {
		return nil, relearnErr
	}
	return &ev, nil
}

// withRelearns makes the evidence the eval's effective one: a participant
// re-learned during the eval was measured — its answers re-asked — under its
// latest learned reference and model ids, which replace the fingerprint
// stage's. The originals stay in the run and its re-learn history.
func (ev *AuthorLLMEvalEvidence) withRelearns(ctx context.Context, db pg.DBI) error {
	relearns, err := AuthorLLMRelearns(ctx, db, ev.RunID)
	if err != nil || len(relearns) == 0 {
		return err
	}
	reference := map[string]AuthorLLMFingerprintReference{}
	expected := map[string][]string{}
	if len(ev.Reference) > 0 && string(ev.Reference) != jsonNull {
		if err = json.Unmarshal(ev.Reference, &reference); err != nil {
			return fmt.Errorf("reading an eval's reference: %w", err)
		}
	}
	if len(ev.ExpectedModels) > 0 && string(ev.ExpectedModels) != jsonNull {
		if err = json.Unmarshal(ev.ExpectedModels, &expected); err != nil {
			return fmt.Errorf("reading an eval's model ids: %w", err)
		}
	}
	for i := range relearns {
		if r := &relearns[i]; r.Status == authorLLMRelearnLearned && r.NewReference != nil {
			reference[r.Participant] = *r.NewReference
			expected[r.Participant] = r.Models
		}
	}
	if ev.Reference, err = json.Marshal(reference); err != nil {
		return err
	}
	ev.ExpectedModels, err = json.Marshal(expected)
	return err
}

// AuthorLLMResolveStart is a production run to start: its kind (resolve, or
// swap on the same machinery), its mode, the evidence and the plan.
type AuthorLLMResolveStart struct {
	// Kind is resolve when empty.
	Kind          models.AuthorLLMRunKind
	ConfigVersion string
	Mode          string
	Evidence      *AuthorLLMEvalEvidence
	Settings      AuthorLLMResolveSettings
	// CreatedBy is the administrator who started it; zero for the
	// autopilot, which only starts a run on registered strata.
	CreatedBy int64
	// RegisteredOnly starts the run on pairs the configuration registered
	// already, and registers none: a planned stratum without its pair
	// refuses the start with ErrAuthorLLMNotRegistered.
	RegisteredOnly bool
	// Within, when set, runs in the start's transaction once the run is
	// written: an error it returns undoes the start.
	Within func(tx *pg.Tx, runID int64) error
}

// ErrAuthorLLMNotRegistered refuses a start on registered pairs only whose
// plan holds a stratum the configuration has not registered.
var ErrAuthorLLMNotRegistered = errors.New("database: a planned LLM stratum is not registered")

// llmEvalSource is the acceptance source of a pair the service registers
// from an eval report (migration 29).
const llmEvalSource = "llm_eval"

// StartAuthorLLMResolveRun creates a running resolve run and, in the same
// transaction (design K, decision R1, option «в»), registers the pair of
// every planned stratum the configuration has not registered yet: source
// llm_eval, the admin who started it, and the report by id and digest, all
// under one new policy version. A run already active refuses with
// ErrAuthorLLMActiveRun and registers nothing; so does, with
// ErrAuthorLLMEvidenceChanged, evidence that is no longer the
// configuration's latest report once the claim lock is held.
func StartAuthorLLMResolveRun(ctx context.Context, db *pg.DB, s *AuthorLLMResolveStart) (id int64, registered int, err error) {
	if s.Evidence == nil || len(s.Settings.Strata) == 0 {
		return 0, 0, ErrAuthorLLMNoEvidence
	}
	settings, err := json.Marshal(s.Settings)
	if err != nil {
		return 0, 0, err
	}
	kind := s.Kind
	if kind == "" {
		kind = models.AuthorLLMRunResolve
	}
	var by interface{}
	if s.CreatedBy > 0 {
		by = s.CreatedBy
	}
	err = RunAuthorLLMTx(ctx, db, func(tx *pg.Tx) error {
		registered = 0
		if _, lockErr := lockAuthorLLM(ctx, tx, nil); lockErr != nil {
			return lockErr
		}
		if TestHookResolveStartLocked != nil {
			TestHookResolveStartLocked()
		}
		// The plan was built from evidence read before the lock; a
		// recomputation publishes under the same lock, so the evidence read
		// now is what the registrations may rest on: the latest report for a
		// swap run, every source report for a resolve run.
		if fenceErr := evidenceStillCurrent(ctx, tx, s, kind); fenceErr != nil {
			return fenceErr
		}
		reference, refErr := authorLLMStartReference(ctx, tx, s.ConfigVersion, s.Evidence, kind)
		if refErr != nil {
			return refErr
		}
		if _, liftErr := liftRunBoundPauses(ctx, tx, s.ConfigVersion); liftErr != nil {
			return liftErr
		}
		if _, insertErr := tx.QueryOneContext(ctx, pg.Scan(&id), `
			INSERT INTO author_llm_run (kind, mode, status, config_version, stage, settings, expected_models,
				reference, created_by_user_id, started_at)
			VALUES (?6, ?0, 'running', ?1, 'enqueue', ?2::jsonb, ?3::jsonb, ?4::jsonb, ?5, now())
			RETURNING id`, s.Mode, s.ConfigVersion, string(settings), string(s.Evidence.ExpectedModels),
			string(reference), by, string(kind)); insertErr != nil {
			return insertErr
		}
		if s.Within != nil {
			if withinErr := s.Within(tx, id); withinErr != nil {
				return withinErr
			}
		}
		if s.RegisteredOnly {
			return plannedPairsRegistered(ctx, tx, s)
		}
		// The acceptance table is small and written only here and by
		// migrations; the lock keeps the new policy version one per start.
		if _, lockErr := tx.ExecContext(ctx,
			`LOCK TABLE author_acceptance_class IN SHARE ROW EXCLUSIVE MODE`); lockErr != nil {
			return fmt.Errorf("locking the acceptance classes: %w", lockErr)
		}
		var policy int
		if _, readErr := tx.QueryOneContext(ctx, pg.Scan(&policy), `
			SELECT greatest(coalesce(max(policy_version::int), 0), ?0) + 1 FROM author_acceptance_class`,
			authornorm.BasePolicyVersion); readErr != nil {
			return fmt.Errorf("reading the policy version: %w", readErr)
		}
		for _, st := range s.Settings.Strata {
			reportID, reportSHA := st.ReportID, s.Evidence.ReportSHA256
			if reportID == 0 {
				reportID = s.Evidence.ReportID
			} else {
				var decodeErr error
				if reportSHA, decodeErr = hex.DecodeString(st.ReportSHA256); decodeErr != nil {
					return fmt.Errorf("reading a stratum's report digest: %w", decodeErr)
				}
			}
			res, regErr := tx.ExecContext(ctx, `
				INSERT INTO author_acceptance_class (policy_version, decision_class, script, config_version,
					evidence_report_sha256, evidence_report_id, evidence_ref, source, registered_by_user_id)
				VALUES (?0, ?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8)
				ON CONFLICT (config_version, decision_class, script) DO NOTHING`,
				strconv.Itoa(policy), string(authornorm.LLMClass(authornorm.DecisionClass(st.Class))), st.Script,
				s.ConfigVersion, reportSHA, reportID,
				"author_llm_eval_report/"+strconv.FormatInt(reportID, 10)+".json", llmEvalSource,
				s.CreatedBy)
			if regErr != nil {
				return fmt.Errorf("registering an LLM pair: %w", regErr)
			}
			registered += res.RowsAffected()
		}
		return nil
	})
	if err != nil {
		switch pgErrorCode(err) {
		case "23505":
			return 0, 0, ErrAuthorLLMActiveRun
		case "23514":
			return 0, 0, ErrAuthorLLMRunEvidence
		}
		return 0, 0, fmt.Errorf("starting a %s run: %w", kind, err)
	}
	return id, registered, nil
}

// plannedPairsRegistered refuses, with ErrAuthorLLMNotRegistered, a plan
// holding a stratum whose pair the configuration has not registered.
func plannedPairsRegistered(ctx context.Context, tx *pg.Tx, s *AuthorLLMResolveStart) error {
	registered, err := AuthorLLMRegisteredPairs(ctx, tx, s.ConfigVersion)
	if err != nil {
		return err
	}
	for name := range s.Settings.Strata {
		st := s.Settings.Strata[name]
		if !registered[AuthorLLMPair(authornorm.DecisionClass(st.Class), st.Script)] {
			return ErrAuthorLLMNotRegistered
		}
	}
	return nil
}

// AuthorLLMPair names a local class and a script as AuthorLLMRegisteredPairs
// keys them.
func AuthorLLMPair(class authornorm.DecisionClass, script string) string {
	return string(class) + "/" + script
}

// AuthorLLMRegisteredPairs are the pairs the configuration registered from
// its eval reports, by AuthorLLMPair of the local class.
func AuthorLLMRegisteredPairs(ctx context.Context, db pg.DBI, version string) (map[string]bool, error) {
	var rows []struct {
		Class  string `pg:"decision_class"`
		Script string `pg:"script"`
	}
	if _, err := db.QueryContext(ctx, &rows, `
		SELECT decision_class, script FROM author_acceptance_class WHERE config_version = ?0 AND source = 'llm_eval'`,
		version); err != nil {
		return nil, fmt.Errorf("reading the registered LLM pairs: %w", err)
	}
	out := make(map[string]bool, len(rows))
	for _, r := range rows {
		if local, ok := authornorm.DecisionClass(r.Class).LLMBase(); ok {
			out[AuthorLLMPair(local, r.Script)] = true
		}
	}
	return out, nil
}

// AuthorLLMReviewInput is an input a production run would ask: its
// fingerprint and extractor version.
type AuthorLLMReviewInput struct {
	SourceFingerprint []byte
	ExtractorVersion  string
}

// AuthorLLMInputsNeverAsked counts the inputs among the given ones the
// configuration has never asked with purpose (no review job of either
// participant).
func AuthorLLMInputsNeverAsked(
	ctx context.Context, db pg.DBI, version string, purpose models.AuthorLLMJobPurpose, inputs []AuthorLLMReviewInput,
) (int, error) {
	if len(inputs) == 0 {
		return 0, nil
	}
	fingerprints := make([][]byte, len(inputs))
	extractors := make([]string, len(inputs))
	for i := range inputs {
		fingerprints[i], extractors[i] = inputs[i].SourceFingerprint, inputs[i].ExtractorVersion
	}
	var n int
	if _, err := db.QueryOneContext(ctx, pg.Scan(&n), `
		SELECT count(*) FROM (SELECT DISTINCT u.fp, u.extractor FROM unnest(?0::bytea[], ?1::text[]) AS u(fp, extractor)) i
		WHERE NOT EXISTS (SELECT 1 FROM author_llm_job j
			WHERE j.source_fingerprint = i.fp AND j.extractor_version = i.extractor
				AND j.config_version = ?2 AND j.purpose = ?3 AND j.eval_item_id IS NULL)`,
		pg.Array(fingerprints), pg.Array(extractors), version, string(purpose)); err != nil {
		return 0, fmt.Errorf("counting the LLM inputs never asked: %w", err)
	}
	return n, nil
}

// evidenceStillCurrent refuses, with ErrAuthorLLMEvidenceChanged, a start
// whose evidence is no longer the configuration's: for a swap run its one
// report is no longer the latest, for a resolve run the reports it was
// planned from are no longer exactly the completed full and stage evals'
// latest versions.
func evidenceStillCurrent(ctx context.Context, tx pg.DBI, s *AuthorLLMResolveStart, kind models.AuthorLLMRunKind) error {
	if kind == models.AuthorLLMRunSwap || len(s.Settings.Sources) == 0 {
		latest, err := LatestAuthorLLMEvidence(ctx, tx, s.ConfigVersion, kind)
		if err != nil {
			return err
		}
		if latest == nil || latest.ReportID != s.Evidence.ReportID ||
			!bytes.Equal(latest.ReportSHA256, s.Evidence.ReportSHA256) {
			return ErrAuthorLLMEvidenceChanged
		}
		return nil
	}
	evs, err := AuthorLLMResolveEvals(ctx, tx, s.ConfigVersion)
	if err != nil {
		return err
	}
	if !slices.Equal(ResolveSources(evs), s.Settings.Sources) {
		return ErrAuthorLLMEvidenceChanged
	}
	return nil
}

// AuthorLLMResolveRun is the running production run (resolve or swap) of a
// configuration as its driver reads it.
type AuthorLLMResolveRun struct {
	ID        int64                   `pg:"id"`
	Kind      models.AuthorLLMRunKind `pg:"kind"`
	Mode      string                  `pg:"mode"`
	Stage     *string                 `pg:"stage"`
	Settings  json.RawMessage         `pg:"settings"`
	Reference json.RawMessage         `pg:"reference"`
}

// RunningAuthorLLMResolveRun reads the configuration's running production
// run — resolve, or swap on the same machinery; nil when there is none.
func RunningAuthorLLMResolveRun(ctx context.Context, db pg.DBI, version string) (*AuthorLLMResolveRun, error) {
	var run AuthorLLMResolveRun
	_, err := db.QueryOneContext(ctx, &run, `
		SELECT id, kind, mode, stage, settings, reference FROM author_llm_run
		WHERE kind IN ('resolve', 'swap') AND status = 'running' AND config_version = ?`, version)
	if errors.Is(err, pg.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the running resolve run: %w", err)
	}
	return &run, nil
}

// EnqueueAuthorLLMReviewJobs inserts the jobs of a running production run —
// review jobs of a resolve run, swap checks of a swap run, all of one purpose
// — in one statement per call; a job whose input already has one under
// the configuration is kept (the pilot's inputs are never asked again by the
// full run). A run that is not running at that moment gets nothing. It
// returns how many were new.
func EnqueueAuthorLLMReviewJobs(ctx context.Context, db *pg.DB, runID int64, jobs []AuthorLLMNewJob) (int, error) {
	if len(jobs) == 0 {
		return 0, nil
	}
	type row struct {
		Slot       string          `json:"slot"`
		FP         string          `json:"fp"`
		Extractor  string          `json:"extractor"`
		Arm        string          `json:"arm"`
		Batch      int             `json:"batch"`
		Mode       string          `json:"mode"`
		Input      json.RawMessage `json:"input"`
		Context    bool            `json:"context"`
		ConfigVers string          `json:"config"`
		Again      bool            `json:"again"`
	}
	purpose := jobs[0].Purpose
	if !purpose.IsResolve() {
		return 0, ErrAuthorLLMInvalidJob
	}
	rows := make([]row, 0, len(jobs))
	for i := range jobs {
		j := &jobs[i]
		if !j.Slot.Valid() || j.BatchSize < 1 || len(j.SourceFingerprint) != 32 || j.ExtractorVersion == "" ||
			j.Purpose != purpose {
			return 0, ErrAuthorLLMInvalidJob
		}
		input, err := json.Marshal(j.Input)
		if err != nil {
			return 0, err
		}
		mode := j.OutputMode
		if mode == "" {
			mode = AuthorLLMDefaultOutputMode
		}
		rows = append(rows, row{Slot: string(j.Slot), FP: hex.EncodeToString(j.SourceFingerprint),
			Extractor: j.ExtractorVersion, Arm: j.Arm, Batch: j.BatchSize, Mode: mode, Input: input,
			Context: j.WithContext, ConfigVers: j.ConfigVersion, Again: j.AskAgainApplyFailed})
	}
	payload, err := json.Marshal(rows)
	if err != nil {
		return 0, err
	}
	inserted := 0
	err = RunAuthorLLMTx(ctx, db, func(tx *pg.Tx) error {
		running, lockErr := LockAuthorLLMRunRunning(ctx, tx, runID)
		if lockErr != nil || !running {
			return lockErr
		}
		res, insertErr := tx.ExecContext(ctx, `
			INSERT INTO author_llm_job (config_version, slot, run_id, purpose, source_fingerprint, extractor_version,
				arm, batch_size, output_mode, input, with_context)
			SELECT r.config, r.slot, ?0, ?2, decode(r.fp, 'hex'), r.extractor, nullif(r.arm, ''), r.batch,
				r.mode, r.input, r.context
			FROM jsonb_to_recordset(?1::jsonb) AS r(slot text, fp text, extractor text, arm text, batch int,
				mode text, input jsonb, context boolean, config text)
			ON CONFLICT DO NOTHING`, runID, string(payload), string(purpose))
		if insertErr != nil {
			return fmt.Errorf("enqueuing review jobs: %w", insertErr)
		}
		inserted = res.RowsAffected()
		// An input already asked under the configuration is asked again
		// whole — its jobs move to this run and start over — when its
		// latest verdict (the newest one that is not held_drift) is settled
		// and failed transiently, or failed to apply on the fingerprint
		// defect when the caller marks it so. The latest outcome decides:
		// an older transient verdict never revives an input whose latest
		// outcome is final, an apply_failed of another cause included. No
		// current verdict may exist either. Jobs this run owns already are
		// never started over: a second enqueue of the run (another driver,
		// or the same one after a pause) finds them asked.
		res, insertErr = tx.ExecContext(ctx, `
			WITH inputs AS (
				SELECT decode(r.fp, 'hex') AS fp, r.extractor, r.config, bool_or(r.again) AS again
				FROM jsonb_to_recordset(?1::jsonb) AS r(fp text, extractor text, config text, again boolean)
				GROUP BY 1, 2, 3
			), again AS (
				SELECT i.* FROM inputs i WHERE `+authorLLMAskAgainSQL+`
			)
			UPDATE author_llm_job j
			SET run_id = ?0, status = 'pending', answer_attempt_id = NULL, finished_at = NULL, call_id = NULL,
				failure_count = 0, invalid_count = 0, retry_single = false, transient_since = NULL,
				last_error_class = ?3, next_attempt_at = now()
			FROM again a
			WHERE j.source_fingerprint = a.fp AND j.extractor_version = a.extractor AND j.config_version = a.config
				AND j.purpose = ?5 AND j.eval_item_id IS NULL AND j.run_id <> ?0
				AND j.status IN ('answered', 'invalid', 'failed')`,
			runID, string(payload), pg.In(authorLLMTransientOutcomes()), authorLLMClassAskedAgain,
			models.AuthorLLMApplyFailed, string(purpose))
		if insertErr != nil {
			return fmt.Errorf("asking review inputs again: %w", insertErr)
		}
		inserted += res.RowsAffected()
		return nil
	})
	return inserted, err
}

// authorLLMAskAgainSQL is true for an input (alias i: fp, extractor, config,
// again) already asked under the configuration that a production run asks
// again: its latest verdict (the newest one that is not held_drift) is
// settled and failed transiently (?2), or failed to apply (?4) when the
// input is marked again; and no verdict of it under the configuration
// (purpose ?5) is current or final otherwise.
const authorLLMAskAgainSQL = `EXISTS (SELECT 1 FROM (SELECT v.settled_at, v.outcome_reason FROM author_llm_verdict v
			WHERE v.source_fingerprint = i.fp AND v.extractor_version = i.extractor
				AND v.purpose = ?5 AND v.config_version = i.config AND v.verdict <> 'held_drift'
			ORDER BY v.id DESC
			LIMIT 1) latest
		WHERE latest.settled_at IS NOT NULL
			AND (latest.outcome_reason IN (?2) OR (i.again AND latest.outcome_reason = ?4)))
	AND NOT EXISTS (SELECT 1 FROM author_llm_verdict v
		WHERE v.source_fingerprint = i.fp AND v.extractor_version = i.extractor
			AND v.purpose = ?5 AND v.config_version = i.config AND v.verdict <> 'held_drift'
			AND (v.outcome_reason IS NULL OR v.outcome_reason NOT IN (?2, ?4)))`

// authorLLMClassAskedAgain marks a review job a later run asks again after
// its input's verdict failed transiently.
const authorLLMClassAskedAgain = "asked_again"

// authorLLMTransientOutcomes are the verdict outcomes a later run asks
// again.
func authorLLMTransientOutcomes() []string {
	return []string{string(models.UnresolvedLLMFailed), string(models.UnresolvedLLMJudgeFailed)}
}

// AuthorLLMTransientInput is an input whose current verdict of a
// configuration failed transiently but whose credits were left unresolved
// for it, as earlier resolve runs applied such a verdict (run 15): the
// population row a resolve run plans from, with the review item's proposal.
type AuthorLLMTransientInput struct {
	AuthorLLMPopulationRow
	ProposalResultID int64 `pg:"proposal_result_id"`
}

// authorLLMTransientInputSQL selects the configuration's (?0) inputs whose
// latest verdict (the newest that is not held_drift) failed transiently
// (?1), with no current verdict,
// credits unresolved for that reason and no admin decision on them, and no
// open review item; ?2 narrows it to one input when not NULL.
const authorLLMTransientInputSQL = `
	SELECT DISTINCT ON (v.source_fingerprint, v.extractor_version) v.source_fingerprint, i.decision_class, r.script,
		r.quality_flags, v.extractor_version, c.source_first_name, c.source_middle_name, c.source_last_name,
		c.source_nickname, 0 AS weight, i.proposal_result_id
	FROM author_llm_verdict v
	JOIN contributor_review_item i ON i.source_fingerprint = v.source_fingerprint
		AND i.reason = 'ambiguous_decision' AND i.resolution = 'automatic' AND i.decision_class IS NOT NULL
	JOIN contributor_normalization_result r ON r.id = i.proposal_result_id
		AND r.extractor_version = v.extractor_version
	JOIN LATERAL (
		SELECT cc.source_first_name, cc.source_middle_name, cc.source_last_name, cc.source_nickname
		FROM book_contributor_credit cc
		JOIN book_metadata_snapshot s ON s.id = cc.snapshot_id AND s.is_current
		WHERE cc.source_fingerprint = v.source_fingerprint AND cc.role = 'author'
			AND s.extractor_version = v.extractor_version
		ORDER BY cc.id
		LIMIT 1) c ON true
	WHERE v.config_version = ?0 AND v.purpose = 'review' AND v.settled_at IS NOT NULL AND v.outcome_reason IN (?1)
		AND (?2::bytea IS NULL OR (v.source_fingerprint = ?2 AND v.extractor_version = ?3))
		AND NOT EXISTS (SELECT 1 FROM author_llm_verdict n
			WHERE n.source_fingerprint = v.source_fingerprint AND n.extractor_version = v.extractor_version
				AND n.purpose = v.purpose AND n.config_version = v.config_version AND n.verdict <> 'held_drift'
				AND n.id > v.id)
		AND NOT EXISTS (SELECT 1 FROM author_llm_verdict w
			WHERE w.source_fingerprint = v.source_fingerprint AND w.extractor_version = v.extractor_version
				AND w.purpose = v.purpose AND w.config_version = v.config_version AND w.verdict <> 'held_drift'
				AND (w.outcome_reason IS NULL OR w.outcome_reason NOT IN (?1)))
		AND NOT EXISTS (SELECT 1 FROM contributor_review_item o
			WHERE o.scope_fingerprint = v.source_fingerprint AND o.reason = 'ambiguous_decision' AND o.status = 'open')
		AND EXISTS (SELECT 1 FROM book_contributor_credit_selection sel
			WHERE sel.source_fingerprint = v.source_fingerprint AND sel.state = 'unresolved'
				AND sel.unresolved_reason = v.outcome_reason AND sel.decided_by_user_id IS NULL)
		AND NOT EXISTS (SELECT 1 FROM book_contributor_credit_selection sel
			WHERE sel.source_fingerprint = v.source_fingerprint AND sel.decided_by_user_id IS NOT NULL)
	ORDER BY v.source_fingerprint, v.extractor_version, i.id DESC`

// AuthorLLMTransientInputs lists the configuration's inputs an earlier run
// left unresolved on a transient failure (authorLLMTransientInputSQL).
func AuthorLLMTransientInputs(ctx context.Context, db pg.DBI, version string) ([]AuthorLLMTransientInput, error) {
	var rows []AuthorLLMTransientInput
	if _, err := db.QueryContext(ctx, &rows, authorLLMTransientInputSQL, version,
		pg.In(authorLLMTransientOutcomes()), nil, ""); err != nil {
		return nil, fmt.Errorf("listing the transiently failed LLM inputs: %w", err)
	}
	return rows, nil
}

// AuthorLLMTransientInputEligible reports whether one input is still one
// AuthorLLMTransientInputs lists: checked again under the input's lock
// before it is reopened.
func AuthorLLMTransientInputEligible(
	ctx context.Context, tx ResolutionTx, version string, fingerprint []byte, extractorVersion string,
) (bool, error) {
	var rows []AuthorLLMTransientInput
	if _, err := tx.QueryContext(ctx, &rows, authorLLMTransientInputSQL, version,
		pg.In(authorLLMTransientOutcomes()), fingerprint, extractorVersion); err != nil {
		return false, fmt.Errorf("checking a transiently failed LLM input: %w", err)
	}
	return len(rows) > 0, nil
}

// AuthorLLMResolveProgress is what a resolve run still waits for: jobs not
// answered yet, verdicts not confirmed yet (an agreed answer the judges have
// not judged, or answers no fingerprint check has covered yet), and
// confirmed verdicts not applied yet.
type AuthorLLMResolveProgress struct {
	OpenJobs    int `pg:"open_jobs"`
	Unconfirmed int `pg:"unconfirmed"`
	Unsettled   int `pg:"unsettled"`
}

// Done reports whether the run has nothing left to wait for.
func (p AuthorLLMResolveProgress) Done() bool {
	return p.OpenJobs == 0 && p.Unconfirmed == 0 && p.Unsettled == 0
}

// AuthorLLMResolveRunProgress counts what a resolve run still waits for.
func AuthorLLMResolveRunProgress(ctx context.Context, db pg.DBI, runID int64) (AuthorLLMResolveProgress, error) {
	var p AuthorLLMResolveProgress
	_, err := db.QueryOneContext(ctx, &p, `
		SELECT
			(SELECT count(*) FROM author_llm_job WHERE run_id = ?0 AND status IN ('pending', 'claimed')) AS open_jobs,
			(SELECT count(*) FROM author_llm_verdict
				WHERE run_id = ?0 AND verdict <> 'held_drift' AND confirmed_at IS NULL) AS unconfirmed,
			(SELECT count(*) FROM author_llm_verdict
				WHERE run_id = ?0 AND verdict <> 'held_drift' AND confirmed_at IS NOT NULL
					AND settled_at IS NULL) AS unsettled`, runID)
	if err != nil {
		return p, fmt.Errorf("reading a resolve run's progress: %w", err)
	}
	return p, nil
}

// AuthorLLMVerdictToApply is a confirmed verdict not applied yet, with what
// its application needs: the pair's agreed reply and input, the judges'
// judgement, and the input's review item (the local class and proposal).
type AuthorLLMVerdictToApply struct {
	ID                int64   `pg:"id"`
	SourceFingerprint []byte  `pg:"source_fingerprint"`
	ExtractorVersion  string  `pg:"extractor_version"`
	Tier              *string `pg:"tier"`
	// The context state of each production job: the excerpt each
	// participant actually answered with.
	ContextStateA string  `pg:"context_state_a"`
	ContextStateB string  `pg:"context_state_b"`
	Judgement     *string `pg:"judgement"`
	// The pair's comparison, its agreed reply and input, and whether a V8
	// rejection made the verdict invalid: the particle hold's evidence.
	AuthorLLMParticleEvidence
	Arm       *string `pg:"arm"`
	BatchSize int     `pg:"batch_size"`
	// The local proposal of the input's latest ambiguous review item.
	DecisionClass    *string  `pg:"decision_class"`
	ProposalResultID *int64   `pg:"proposal_result_id"`
	ProposalScript   *string  `pg:"script"`
	QualityFlags     []string `pg:"quality_flags,array"`
}

// authorLLMVerdictsToApplySQL lists up to ?1 confirmed, unapplied verdicts
// of run ?0, oldest first; {{proposal}} is the lateral that gives each its
// local class, local result, script and flags.
const authorLLMVerdictsToApplySQL = `
		SELECT v.id, v.source_fingerprint, v.extractor_version, v.verdict, v.tier, j.context_state AS context_state_a,
			jb.context_state AS context_state_b, v.judgement, a.reply, j.input, ` + authorLLMParticleRejectedSQL + `
				AS particle_rejected, j.arm, j.batch_size, i.decision_class, i.proposal_result_id, r.script,
			r.quality_flags
		FROM author_llm_verdict v
		JOIN author_llm_job j ON j.id = v.job_a_id
		JOIN author_llm_job jb ON jb.id = v.job_b_id
		LEFT JOIN author_llm_attempt a ON a.id = v.attempt_a_id
		LEFT JOIN LATERAL ({{proposal}}) i ON true
		LEFT JOIN contributor_normalization_result r ON r.id = i.proposal_result_id
		WHERE v.run_id = ?0 AND v.verdict <> 'held_drift' AND v.confirmed_at IS NOT NULL AND v.settled_at IS NULL
		ORDER BY v.id
		LIMIT ?1`

// authorLLMReviewProposalSQL: a review input's local proposal is its latest
// ambiguous review item's.
const authorLLMReviewProposalSQL = `
			SELECT ri.decision_class, ri.proposal_result_id FROM contributor_review_item ri
			WHERE ri.scope_fingerprint = v.source_fingerprint AND ri.reason = 'ambiguous_decision'
			ORDER BY ri.id DESC LIMIT 1`

// authorLLMSwapProposalSQL: a swap candidate's local result is the
// structured_person result its credits are selected on, and its class is
// swap.
const authorLLMSwapProposalSQL = `
			SELECT 'swap'::text AS decision_class, sel.result_id AS proposal_result_id
			FROM book_contributor_credit c
			JOIN book_metadata_snapshot s ON s.id = c.snapshot_id AND s.is_current
				AND s.extractor_version = v.extractor_version
			JOIN book_contributor_credit_selection sel ON sel.credit_id = c.id
			JOIN contributor_normalization_result lr ON lr.id = sel.result_id
				AND lr.decision_class = 'structured_person'
			WHERE c.source_fingerprint = v.source_fingerprint AND c.role = 'author'
			ORDER BY c.id LIMIT 1`

// AuthorLLMVerdictsToApply lists up to limit confirmed, unapplied verdicts
// of a run, oldest first: of a resolve run with each input's review
// proposal, of a swap run with its selected local result.
func AuthorLLMVerdictsToApply(
	ctx context.Context, db pg.DBI, runID int64, kind models.AuthorLLMRunKind, limit int,
) ([]AuthorLLMVerdictToApply, error) {
	proposal := authorLLMReviewProposalSQL
	if kind == models.AuthorLLMRunSwap {
		proposal = authorLLMSwapProposalSQL
	}
	var rows []AuthorLLMVerdictToApply
	_, err := db.QueryContext(ctx, &rows, strings.Replace(authorLLMVerdictsToApplySQL, "{{proposal}}", proposal, 1),
		runID, limit)
	if err != nil {
		return nil, fmt.Errorf("listing the verdicts to apply: %w", err)
	}
	return rows, nil
}

// AuthorLLMSelectedPolicy is the highest policy version the input's current
// author credits are selected under; 0 when none is.
func AuthorLLMSelectedPolicy(ctx context.Context, tx ResolutionTx, fingerprint []byte, extractorVersion string) (int, error) {
	var policy int
	if _, err := tx.QueryOneContext(ctx, pg.Scan(&policy), `
		SELECT coalesce(max(sel.policy_version::int), 0) FROM book_contributor_credit c
		JOIN book_metadata_snapshot s ON s.id = c.snapshot_id AND s.is_current AND s.extractor_version = ?1
		JOIN book_contributor_credit_selection sel ON sel.credit_id = c.id AND sel.state = 'selected'
		WHERE c.source_fingerprint = ?0 AND c.role = 'author' AND sel.policy_version ~ '^[0-9]+$'`,
		fingerprint, extractorVersion); err != nil {
		return 0, fmt.Errorf("reading an input's policy version: %w", err)
	}
	return policy, nil
}

// AuthorLLMRegistration is the policy version under which the configuration
// registered an LLM class for a script; "" when it did not.
func AuthorLLMRegistration(ctx context.Context, db pg.DBI, version string, class authornorm.DecisionClass, script string) (string, error) {
	var policy string
	_, err := db.QueryOneContext(ctx, pg.Scan(&policy), `
		SELECT policy_version FROM author_acceptance_class
		WHERE config_version = ?0 AND decision_class = ?1 AND script = ?2 AND source = 'llm_eval'`,
		version, string(class), script)
	if errors.Is(err, pg.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading an LLM registration: %w", err)
	}
	return policy, nil
}

const insertLLMResultSQL = `INSERT INTO contributor_normalization_result
	(source_fingerprint, normalization_key, extractor_version, normalizer_version, result_schema_version,
	 method, kind, status, decision_class, given_name, additional_names, family_name, nickname, prefix,
	 suffix, display_name, sort_name, search_key, script, quality_flags)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (normalization_key) WHERE method = 'llm' DO NOTHING
RETURNING id`

// InsertLLMResult stores a valid LLM result and returns its ID; a key stored
// before returns that row: one immutable LLM result per input and
// configuration.
func InsertLLMResult(ctx context.Context, db pg.DBI, r *authornorm.Result) (int64, error) {
	if err := r.Validate(); err != nil {
		return 0, err
	}
	if r.Method != authornorm.MethodLLM {
		return 0, ErrNotLocalResult
	}
	var id int64
	_, err := db.QueryOneContext(ctx, pg.Scan(&id), insertLLMResultSQL, resultInsertParams(r)...)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, pg.ErrNoRows) {
		return 0, fmt.Errorf("storing an LLM result: %w", err)
	}
	_, err = db.QueryOneContext(ctx, pg.Scan(&id), `SELECT id FROM contributor_normalization_result
		WHERE normalization_key = ? AND method = 'llm'`, r.NormalizationKey[:])
	if err != nil {
		return 0, fmt.Errorf("reading the stored LLM result: %w", err)
	}
	return id, nil
}

// AuthorLLMVerdictApplication is how a verdict was applied: the selected result and
// its policy version, or the reason it was not.
type AuthorLLMVerdictApplication struct {
	ResultID      *int64
	PolicyVersion *string
	Reason        *string
	Stratum       string
	// KeepReview: the application leaves the input's credits and review as
	// they are — the particle rule holds the verdict for manual review.
	KeepReview bool
}

// SettleAuthorLLMVerdict records how a confirmed verdict was applied. A
// verdict settled before is left as it is; it reports whether this call
// settled it.
func SettleAuthorLLMVerdict(ctx context.Context, tx ResolutionTx, verdictID int64, s *AuthorLLMVerdictApplication) (bool, error) {
	var stratum interface{}
	if s.Stratum != "" {
		stratum = s.Stratum
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE author_llm_verdict SET settled_at = now(), result_id = ?1, policy_version = ?2, outcome_reason = ?3,
			stratum = ?4
		WHERE id = ?0 AND settled_at IS NULL AND confirmed_at IS NOT NULL AND verdict <> 'held_drift'`,
		verdictID, s.ResultID, s.PolicyVersion, s.Reason, stratum)
	if err != nil {
		return false, fmt.Errorf("settling an LLM verdict: %w", err)
	}
	return res.RowsAffected() == 1, nil
}

// CurrentAuthorCredits counts the input's author credits in current
// snapshots: zero once a rescan removed the input.
func CurrentAuthorCredits(ctx context.Context, tx ResolutionTx, fingerprint []byte, extractorVersion string) (int, error) {
	var n int
	if _, err := tx.QueryOneContext(ctx, pg.Scan(&n), `SELECT count(*) FROM book_contributor_credit c
		JOIN book_metadata_snapshot s ON s.id = c.snapshot_id
		WHERE c.source_fingerprint = ?0 AND s.extractor_version = ?1 AND s.is_current AND c.role = 'author'`,
		fingerprint, extractorVersion); err != nil {
		return 0, fmt.Errorf("counting an input's credits: %w", err)
	}
	return n, nil
}

// CloseAutomaticReviewItems closes the input's open ambiguous review item as
// decided by the service: with the LLM result it selected, or none.
func CloseAutomaticReviewItems(ctx context.Context, tx ResolutionTx, fingerprint []byte, resultID *int64) (int, error) {
	res, err := tx.ExecContext(ctx, `
		UPDATE contributor_review_item SET status = 'closed', resolution = 'automatic', resolution_result_id = ?1,
			finished_at = now()
		WHERE scope_fingerprint = ?0 AND reason = 'ambiguous_decision' AND status = 'open'`, fingerprint, resultID)
	if err != nil {
		return 0, fmt.Errorf("closing a review item automatically: %w", err)
	}
	return res.RowsAffected(), nil
}

// authorLLMDecidingPurposeSQL is true for a verdict (alias v) that can
// decide its input: a review verdict, or a swap verdict that selected a
// result. A swap that was not applied changes nothing — the local selection
// stays — so it decides nothing either.
const authorLLMDecidingPurposeSQL = `(v.purpose = 'review' OR (v.purpose = 'swap_check' AND v.result_id IS NOT NULL))`

// TestHookAfterLLMOutcomeRead is called, when set, right after the resolver
// read an input's settled LLM outcome: a test seam to interleave a
// concurrent writer at that point. Production code never sets it.
var TestHookAfterLLMOutcomeRead func(fingerprint []byte, found bool)

// AuthorLLMOutcome is the LLM layer's settled decision on an input: the
// selected LLM result, or the reason it stayed unresolved.
type AuthorLLMOutcome struct {
	ResultID      *int64  `pg:"result_id"`
	DecisionClass *string `pg:"decision_class"`
	PolicyVersion *string `pg:"policy_version"`
	Reason        *string `pg:"outcome_reason"`
	AuthorLLMParticleEvidence
}

// SettledAuthorLLMOutcome is the latest applied LLM decision on an input of
// any configuration; nil when the LLM layer has not decided it (an
// application that failed, a gone input or a transient failure decides
// nothing), or when the particle rule holds that decision for manual review
// (a V8 rejection, or a stored reply that fails V8 now): its result is not
// reused and its reason not inherited.
func SettledAuthorLLMOutcome(ctx context.Context, db pg.DBI, fingerprint []byte, extractorVersion string) (*AuthorLLMOutcome, error) {
	var out AuthorLLMOutcome
	_, err := db.QueryOneContext(ctx, &out, `
		SELECT v.result_id, r.decision_class, v.policy_version, v.outcome_reason, v.verdict,
			`+authorLLMParticleRejectedSQL+` AS particle_rejected, a.reply, j.input
		FROM author_llm_verdict v
		LEFT JOIN contributor_normalization_result r ON r.id = v.result_id
		LEFT JOIN author_llm_attempt a ON a.id = v.attempt_a_id
		LEFT JOIN author_llm_job j ON j.id = v.job_a_id
		WHERE v.source_fingerprint = ?0 AND v.extractor_version = ?1 AND `+authorLLMDecidingPurposeSQL+`
			AND v.settled_at IS NOT NULL AND v.verdict <> 'held_drift'
			AND (v.outcome_reason IS NULL OR v.outcome_reason NOT IN (?2))
		ORDER BY v.settled_at DESC, v.id DESC
		LIMIT 1`, fingerprint, extractorVersion, pg.In(models.AuthorLLMUndecidedOutcomes()))
	if errors.Is(err, pg.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the LLM outcome of an input: %w", err)
	}
	if out.ParticleHeld() {
		return nil, nil
	}
	return &out, nil
}

// AuthorLLMResolveCount is one stratum's and outcome's verdict count of a
// resolve run.
type AuthorLLMResolveCount struct {
	Stratum string  `pg:"stratum"`
	Reason  *string `pg:"outcome_reason"`
	Applied bool    `pg:"applied"`
	Count   int     `pg:"count"`
}

// AuthorLLMUnknownStratum names, in a resolve report, the verdicts settled
// without a stratum (an input whose stratum could not be read back).
const AuthorLLMUnknownStratum = "unknown"

// AuthorLLMResolveCounts counts a resolve run's settled verdicts by stratum
// and outcome.
func AuthorLLMResolveCounts(ctx context.Context, db pg.DBI, runID int64) ([]AuthorLLMResolveCount, error) {
	var rows []AuthorLLMResolveCount
	_, err := db.QueryContext(ctx, &rows, `
		SELECT coalesce(stratum, ?1) AS stratum, outcome_reason, result_id IS NOT NULL AS applied, count(*) AS count
		FROM author_llm_verdict
		WHERE run_id = ?0 AND settled_at IS NOT NULL AND verdict <> 'held_drift'
		GROUP BY 1, 2, 3 ORDER BY 1, 2`, runID, AuthorLLMUnknownStratum)
	if err != nil {
		return nil, fmt.Errorf("counting a resolve run's verdicts: %w", err)
	}
	return rows, nil
}

// StoreAuthorLLMResolveReport writes a resolve run's report and completes the
// run, in one transaction, if the run is running at that moment; a report
// already written is kept.
func StoreAuthorLLMResolveReport(ctx context.Context, db *pg.DB, runID int64, report []byte) error {
	return RunAuthorLLMTx(ctx, db, func(tx *pg.Tx) error {
		running, err := LockAuthorLLMRunRunning(ctx, tx, runID)
		if err != nil || !running {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO author_llm_resolve_report (run_id, report, report_sha256)
			VALUES (?0, ?1::jsonb, sha256(convert_to((?1::jsonb)::text, 'UTF8')))
			ON CONFLICT (run_id) DO NOTHING`, runID, string(report)); err != nil {
			return fmt.Errorf("storing a resolve report: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE author_llm_run SET status = 'completed', paused_reason = NULL, finished_at = now(), stage = 'done'
			WHERE id = ?0 AND status = 'running'`, runID); err != nil {
			return fmt.Errorf("completing a resolve run: %w", err)
		}
		return nil
	})
}

// AuthorLLMResolveReport is a stored resolve report.
type AuthorLLMResolveReport struct {
	Report       string    `pg:"report"`
	ReportSHA256 []byte    `pg:"report_sha256"`
	CreatedAt    time.Time `pg:"created_at"`
}

// GetAuthorLLMResolveReport reads a resolve run's report; pg.ErrNoRows when
// it has none.
func GetAuthorLLMResolveReport(ctx context.Context, db pg.DBI, runID int64) (*AuthorLLMResolveReport, error) {
	var r AuthorLLMResolveReport
	if _, err := db.QueryOneContext(ctx, &r, `
		SELECT report::text AS report, report_sha256, created_at FROM author_llm_resolve_report WHERE run_id = ?`,
		runID); err != nil {
		return nil, err
	}
	return &r, nil
}

// llmPrecedence enforces LLM > local for every local automatic writer: a
// local outcome (reconcile, the local stream, a failed local job) on an input
// the LLM layer has decided becomes that decision — its selected LLM result,
// or unresolved with its reason on the local result. The decision is read
// under the input's lock, the lock the resolve run holds while it applies a
// verdict, so it cannot be applied between this read and the writes that
// follow: an application either committed before the read (and is seen) or
// waits for this transaction (and overwrites it after).
func llmPrecedence(
	ctx context.Context, db ResolutionTx, fingerprint []byte, extractorVersion string, out *AutomaticOutcome,
) (*AutomaticOutcome, error) {
	if err := LockNormalizationInput(ctx, db, fingerprint, extractorVersion); err != nil {
		return nil, err
	}
	decided, err := SettledAuthorLLMOutcome(ctx, db, fingerprint, extractorVersion)
	if err != nil {
		return nil, err
	}
	if TestHookAfterLLMOutcomeRead != nil {
		TestHookAfterLLMOutcomeRead(fingerprint, decided != nil)
	}
	if decided == nil {
		return out, nil
	}
	if llm := decided.outcome(out); llm != nil {
		return llm, nil
	}
	return out, nil
}

// outcome is the resolver's outcome of the LLM decision for an input whose
// local outcome is local: the selected LLM result, or unresolved on the local
// result with the LLM's reason. nil when the decision cannot stand in (a
// failed local job has no result to leave unresolved on).
func (o *AuthorLLMOutcome) outcome(local *AutomaticOutcome) *AutomaticOutcome {
	if o.ResultID != nil {
		policy, err := strconv.Atoi(derefString(o.PolicyVersion))
		if err != nil || o.DecisionClass == nil {
			return nil
		}
		return &AutomaticOutcome{ResultID: *o.ResultID, DecisionClass: authornorm.DecisionClass(*o.DecisionClass),
			Decision: authornorm.Decision{Outcome: authornorm.OutcomeSelected, PolicyVersion: policy}, LLM: true}
	}
	if o.Reason == nil || local.Failed || local.ResultID <= 0 {
		return nil
	}
	return &AutomaticOutcome{ResultID: local.ResultID, DecisionClass: local.DecisionClass, LLM: true,
		Decision: authornorm.Decision{Outcome: authornorm.OutcomeUnresolved, Reason: authornorm.UnresolvedReason(*o.Reason)}}
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
