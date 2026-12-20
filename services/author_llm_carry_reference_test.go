package services_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopds-api/database"
	"gopds-api/internal/authornorm/llmeval"
	"gopds-api/internal/authornorm/llmreq"
	"gopds-api/models"
	"gopds-api/services"

	"github.com/go-pg/pg/v10"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// carriedReference is a run's fingerprint references by participant.
func carriedReference(t *testing.T, e *llmEnv, run int64) map[string]database.AuthorLLMFingerprintReference {
	t.Helper()
	row, err := database.GetAuthorLLMRun(context.Background(), e.db, run)
	require.NoError(t, err)
	var out map[string]database.AuthorLLMFingerprintReference
	require.NoError(t, json.Unmarshal(row.Reference, &out))
	return out
}

// insertLearnedRelearn records a settled re-learn of run directly, at offset
// from the evidence run's finish. The model-validation and age/kind tests use
// this rather than re-running a provider they are not about.
func insertLearnedRelearn(
	t *testing.T,
	e *llmEnv,
	run, evidenceRun int64,
	slot llmreq.Slot,
	prompt int64,
	models []string,
	offset string,
) {
	t.Helper()
	old, err := json.Marshal(database.AuthorLLMFingerprintReference{PromptTokens: checkPrompt, OutputMode: "json_schema"})
	require.NoError(t, err)
	newer, err := json.Marshal(database.AuthorLLMFingerprintReference{PromptTokens: prompt, OutputMode: "json_schema"})
	require.NoError(t, err)
	ids, err := json.Marshal(models)
	require.NoError(t, err)
	_, err = e.db.Exec(`
		INSERT INTO author_llm_relearn (run_id, config_version, slot, status, repeats, reasoning, output_mode,
			old_reference, new_reference, models, started_at, finished_at)
		SELECT ?0, ?1, ?2, 'learned', 3, false, 'json_schema', ?3::jsonb, ?4::jsonb, ?5::jsonb,
			evidence.finished_at + ?6::interval - interval '1 minute', evidence.finished_at + ?6::interval
		FROM author_llm_run evidence WHERE evidence.id = ?7`,
		run, e.version, string(slot), string(old), string(newer), string(ids), offset, evidenceRun)
	require.NoError(t, err)
}

func TestAuthorLLMRelearnCarriesItsReferenceIntoTheNextResolveRun(t *testing.T) {
	e := newLLMEnv(t)
	e.settings.FingerprintEvery = 3
	ingestEvalCatalogue(t, e)
	ctx := context.Background()
	e.completedFullEval(t, true, []llmeval.StratumDecision{passedStratum("initials.cyrl", "A", 1, "confirm", "restructure")}, nil)
	var prompt atomic.Int64
	e.fake.setRespond(switchingJudge(&prompt, nil))
	first, err := e.llmAdmin().Start(ctx, "resolve", "pilot", e.adminUser())
	require.NoError(t, err)
	d, w := e.resolveDriver(), e.worker()
	step := func() error { _, stepErr := d.Step(ctx); return stepErr }
	stepUntil(t, step, w, func() bool {
		return e.count(`SELECT count(*) FROM author_llm_job WHERE run_id = ? AND slot = 'judge_b' AND status = 'answered'`,
			first.ID) > 0
	})
	prompt.Store(checkPrompt + 50)
	stepUntil(t, step, w, func() bool { return e.state("judge_b").PausedReason != nil })
	require.Equal(t, "drift", deref(e.state("judge_b").PausedReason))
	require.NoError(t, e.llmAdmin().ResumeParticipant(ctx, "judge_b"))
	e.resolveUntilDone(first.ID)
	rows := e.judgeBRelearns(first.ID)
	require.Len(t, rows, 1)
	require.Equal(t, "learned", rows[0].Status)

	second, err := e.llmAdmin().Start(ctx, "resolve", "pilot", e.adminUser())
	require.NoError(t, err)
	reference := carriedReference(t, e, second.ID)
	assert.Equal(t, int64(checkPrompt+50), reference["judge_b"].PromptTokens)
	assert.Equal(t, int64(checkPrompt), reference["production_a"].PromptTokens)
	assert.Equal(t, int64(checkPrompt), reference["production_b"].PromptTokens)
	assert.Equal(t, int64(checkPrompt), reference["judge_a"].PromptTokens)
	e.resolveUntilDone(second.ID)
	assert.Nil(t, e.state("judge_b").PausedReason)
}

const mergeLearnedPrompt = int64(950)

func mergePromptDrift(prompt *atomic.Int64) func(req *fakeRequest) fakeReply {
	return func(req *fakeRequest) fakeReply {
		reply := mergeStub(req)
		if strings.Contains(req.User, "Сергей Лукьяненко") && req.Model == "claude-opus-5" &&
			prompt.Load() != 0 {
			reply.Prompt = prompt.Load()
		}
		return reply
	}
}

func TestAuthorLLMRelearnCarriesItsReferenceIntoTheNextMergeRun(t *testing.T) {
	f := newApplyFixture(t, mergeStub)
	f.e.settings.FingerprintEvery = 2
	f.registerSwap()
	ctx := context.Background()
	f.renew(fillKing, fillAsimov)
	var prompt atomic.Int64
	f.e.fake.setRespond(mergePromptDrift(&prompt))
	prompt.Store(mergeLearnedPrompt)
	first := f.startMergeRun()
	driver := services.NewAuthorLLMMergeRunDriver(f.e.db, f.m.version, time.Millisecond)
	w := f.e.mergeWorker(f.m)
	step := func() error { _, stepErr := driver.Step(ctx); return stepErr }
	stepUntil(t, step, w, func() bool {
		st, err := database.GetAuthorLLMProviderState(ctx, f.e.db, f.m.version, llmreq.SlotJudgeB)
		require.NoError(t, err)
		return st.PausedReason != nil
	})
	_, err := database.ResumeAuthorLLMParticipantRelearning(ctx, f.e.db,
		&database.AuthorLLMResume{ConfigVersion: f.m.version, Slot: llmreq.SlotJudgeB, Repeats: 3})
	require.NoError(t, err)
	f.stepMergeRun(first, false)

	f.renew(fillBradbury)
	second := f.startMergeRun()
	reference := carriedReference(t, f.e, second)
	assert.Equal(t, mergeLearnedPrompt, reference["judge_b"].PromptTokens)
	assert.Equal(t, int64(700), reference["production_a"].PromptTokens)
	assert.Equal(t, int64(800), reference["production_b"].PromptTokens)
	assert.Equal(t, int64(700), reference["judge_a"].PromptTokens)
	f.stepMergeRun(second, false)
	st, err := database.GetAuthorLLMProviderState(ctx, f.e.db, f.m.version, llmreq.SlotJudgeB)
	require.NoError(t, err)
	assert.Nil(t, st.PausedReason)
}

func TestAuthorLLMRelearnWithAnUnexpectedModelIsNotCarried(t *testing.T) {
	e := newLLMEnv(t)
	ctx := context.Background()
	evidenceRun := e.completedFullEval(t, true,
		[]llmeval.StratumDecision{passedStratum("initials.cyrl", "A", 1, "confirm", "restructure")}, nil)
	first := e.run(&database.AuthorLLMRunSpec{})
	require.NoError(t, database.CompleteAuthorLLMRun(ctx, e.db, first))
	insertLearnedRelearn(t, e, first, evidenceRun, llmreq.SlotJudgeB, checkPrompt+50,
		[]string{"claude-opus-6"}, "1 minute")

	second, err := e.llmAdmin().Start(ctx, "resolve", "pilot", e.adminUser())
	require.NoError(t, err)
	reference := carriedReference(t, e, second.ID)
	assert.Equal(t, int64(checkPrompt), reference["judge_b"].PromptTokens)
}

func TestAuthorLLMRelearnOlderThanEvidenceOrOfAnotherKindIsNotCarried(t *testing.T) {
	for name, older := range map[string]bool{"older than the evidence": true, "of another run kind": false} {
		t.Run(name, func(t *testing.T) {
			e := newLLMEnv(t)
			ctx := context.Background()
			evidenceRun := e.completedFullEval(t, true,
				[]llmeval.StratumDecision{passedStratum("initials.cyrl", "A", 1, "confirm", "restructure")}, nil)
			first := e.run(&database.AuthorLLMRunSpec{})
			require.NoError(t, database.CompleteAuthorLLMRun(ctx, e.db, first))
			run, offset := first, "1 minute"
			if older {
				offset = "-1 minute"
			} else {
				_, err := e.db.QueryOne(pg.Scan(&run), `INSERT INTO author_llm_run
					(kind, mode, status, config_version, stage, settings, expected_models, reference, started_at, finished_at)
					SELECT 'merge', 'full', 'completed', config_version, 'done', settings, expected_models, reference,
						started_at, finished_at
					FROM author_llm_run WHERE id = ?
					RETURNING id`, first)
				require.NoError(t, err)
			}
			insertLearnedRelearn(t, e, run, evidenceRun, llmreq.SlotJudgeB, checkPrompt+50,
				[]string{"claude-opus-5"}, offset)

			second, err := e.llmAdmin().Start(ctx, "resolve", "pilot", e.adminUser())
			require.NoError(t, err)
			reference := carriedReference(t, e, second.ID)
			assert.Equal(t, int64(checkPrompt), reference["judge_b"].PromptTokens)
		})
	}
}

func TestAuthorLLMRelearnCarriedReferenceStillDriftsWhenProviderChanges(t *testing.T) {
	e := newLLMEnv(t)
	ctx := context.Background()
	evidenceRun := e.completedFullEval(t, true,
		[]llmeval.StratumDecision{passedStratum("initials.cyrl", "A", 1, "confirm", "restructure")}, nil)
	first := e.run(&database.AuthorLLMRunSpec{})
	require.NoError(t, database.CompleteAuthorLLMRun(ctx, e.db, first))
	insertLearnedRelearn(t, e, first, evidenceRun, llmreq.SlotJudgeB, checkPrompt+50,
		[]string{"claude-opus-5"}, "1 minute")
	var prompt atomic.Int64
	prompt.Store(checkPrompt + 50)
	e.fake.setRespond(switchingJudge(&prompt, nil))
	second, err := e.llmAdmin().Start(ctx, "resolve", "pilot", e.adminUser())
	require.NoError(t, err)
	require.Equal(t, int64(checkPrompt+50), carriedReference(t, e, second.ID)["judge_b"].PromptTokens)

	prompt.Store(checkPrompt + 70)
	claim := claimProcess(t, e.worker(), llmreq.SlotJudgeB)
	require.Equal(t, models.AuthorLLMCallFingerprint, claim.Kind)
	assert.Equal(t, "drift", deref(e.state("judge_b").PausedReason))
}
