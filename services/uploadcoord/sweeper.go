package uploadcoord

import (
	"bytes"
	"context"
	"errors"
	"time"

	"gopds-api/database"
	"gopds-api/internal/objectstore"
	"gopds-api/logging"
	"gopds-api/models"
)

const (
	sweepEvery = time.Minute
	// staleAfter is how long intake and a reservation may stay open before
	// the sweeper looks at them.
	staleAfter = 15 * time.Minute
	// reconcileEvery is the pass over the whole uploads prefix.
	reconcileEvery = 24 * time.Hour
)

// sweepLoop sweeps at once and every minute, and reconciles the released
// rows against the store at once and once a day, until ctx ends.
func (c *Coordinator) sweepLoop(ctx context.Context) {
	ticker := time.NewTicker(sweepEvery)
	defer ticker.Stop()
	var lastReconcile time.Time
	for {
		if err := c.sweep(ctx); err != nil && ctx.Err() == nil {
			logging.Errorf("Upload coordinator: sweep: %v", err)
		}
		if time.Since(lastReconcile) >= reconcileEvery {
			if err := c.reconcileReleased(ctx); err != nil && ctx.Err() == nil {
				logging.Errorf("Upload coordinator: reconciling released objects: %v", err)
			} else if err == nil {
				lastReconcile = time.Now()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// sweep settles what intake and dead attempts left behind: intake older
// than staleAfter is finished when its original is in the store and failed
// as intake_lost when it is not; stale reservations are reconciled with the
// store; drafts past DraftExpiry are withdrawn. One record's failure does
// not stop the others; the first error is returned.
func (c *Coordinator) sweep(ctx context.Context) error {
	var first error
	keep := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	receiving, err := database.StaleReceiving(ctx, c.db, staleAfter)
	keep(err)
	for i := range receiving {
		keep(c.settleReceiving(ctx, &receiving[i]))
	}
	stale, err := database.StaleReservations(ctx, c.db, staleAfter)
	keep(err)
	for i := range stale {
		_, recErr := database.ReconcileObject(ctx, c.db, c.store, stale[i].ID, uploadWriteWindow)
		keep(recErr)
	}
	expired, err := database.ExpireDrafts(ctx, c.db, c.cfg.DraftExpiry)
	keep(err)
	if expired > 0 {
		logging.Infof("Upload coordinator: %d drafts expired", expired)
	}
	return first
}

// settleReceiving finishes or fails one stale intake by what the store holds
// under its original's key.
func (c *Coordinator) settleReceiving(ctx context.Context, up *models.Upload) error {
	obj := &models.UploadObject{}
	if err := c.db.ModelContext(ctx, obj).Where("upload_id = ? AND kind = ?", up.ID, models.UploadObjectOriginal).
		Select(); err != nil {
		return err
	}
	size, sha, err := c.store.Digest(ctx, c.store.Key(obj.ObjectKey))
	switch {
	case err == nil && size == up.OriginalSize && bytes.Equal(sha, up.OriginalSHA256):
		// The bytes intake reserved are there: written, then on to processing.
		if resolveErr := database.ResolveObjectWritten(ctx, c.db, obj.ID, size, sha); resolveErr != nil {
			return resolveErr
		}
		return database.FinishReceiving(ctx, c.db, up.ID, obj.ID, sha, size)
	case err != nil && !errors.Is(err, objectstore.ErrNotFound):
		return err
	}
	// No original, or other bytes than intake reserved: the intake is lost.
	if failErr := database.FailLostReceiving(ctx, c.db, up.ID); failErr != nil {
		return failErr
	}
	_, err = database.ReconcileObject(ctx, c.db, c.store, obj.ID, uploadWriteWindow)
	return err
}

// reconcileReleased lists the uploads prefix and reconciles every object
// whose ledger row is released: a PUT that landed after its row was released
// is charged again. Nothing is deleted.
func (c *Coordinator) reconcileReleased(ctx context.Context) error {
	names, err := c.store.Names(ctx)
	if err != nil {
		return err
	}
	ids, err := database.ReleasedObjectsByKey(ctx, c.db, names)
	if err != nil {
		return err
	}
	var first error
	for _, id := range ids {
		if _, recErr := database.ReconcileObject(ctx, c.db, c.store, id, uploadWriteWindow); recErr != nil && first == nil {
			first = recErr
		}
	}
	return first
}
