//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtask"
)

// Only the new, exclusive collector can run this pass. Never wait for a
// surviving child on the startup path or while holding a registry lock.
func (s *Station) startImageRecovery() {
	pending, err := s.registry.InterruptedImages(s.ctx)
	if err != nil || len(pending) == 0 {
		return
	}
	// Publish the pending IDs before serving the first reconnected client.
	for _, item := range pending {
		s.imageRecoveries.Store(item.TaskID, struct{}{})
	}
	s.workers.Go(func() { s.resumeInterruptedImages(pending) })
}

// Take the live hint before reading any receipts. Otherwise a concurrent
// retry could leave a client with an old, terminal snapshot and no reason
// to poll again. Pending IDs only exist during collector startup recovery.
func (s *Station) taskReceipt(ctx context.Context, q stationtask.ReceiptQuery) (stationtask.ReceiptReply, error) {
	s.imageRecoveries.Range(func(key, _ any) bool {
		if q.PendingImages == nil {
			q.PendingImages = make(map[string]bool)
		}
		q.PendingImages[key.(string)] = true
		return true
	})
	return s.registry.Receipt(ctx, q)
}

func (s *Station) resumeInterruptedImages(pending []stationtask.InterruptedImage) {
	var retry []stationtask.InterruptedImage
	for delay := 250 * time.Millisecond; len(pending) > 0; delay = min(delay*2, 10*time.Second) {
		waiting := pending[:0]
		for _, item := range pending {
			if s.ctx.Err() != nil || s.registry.Lost() {
				return
			}
			// Wait for both readers and workers. Do not remove the legacy
			// lock before WithClaims has excluded every active reader.
			var checked, released bool
			err := s.artifacts.WithClaims([]string{item.ArtifactID}, true, func() error {
				if s.registry.Degraded() {
					return stationowner.ErrBusy
				}
				checked = true
				if e := stationowner.CheckInterruptedTask(s.config.Base, item.TaskID, item.TrackedWorker); e != nil {
					return e
				}
				var e error
				released, e = s.registry.ReleaseStoppedImage(s.ctx, item)
				return e
			})
			if !checked || errors.Is(err, stationowner.ErrBusy) {
				waiting = append(waiting, item)
				continue
			}
			if err == nil && released && item.Retry {
				retry = append(retry, item)
			} else {
				s.imageRecoveries.Delete(item.TaskID)
			}
		}
		pending = waiting
		if len(pending) > 0 {
			select {
			case <-s.ctx.Done():
				return
			case <-time.After(delay):
			}
		}
	}
	// One recovery hold can block the whole cache pool. Reconcile the
	// complete set first, then use ordinary bounded admission and execution.
	for _, item := range retry {
		// Launch only once. A refused admission leaves the source ready
		// for manual preparation, with no replacement ID on its receipt.
		err := s.retryInterruptedImage(item)
		s.imageRecoveries.Delete(item.TaskID)
		if err != nil && s.registry.Lost() {
			return
		}
	}
}

func (s *Station) retryInterruptedImage(item stationtask.InterruptedImage) error {
	s.imageAdmission.Lock()
	defer s.imageAdmission.Unlock()
	if s.config.Flash == nil || s.degrading() {
		return nil
	}
	o := stationartifact.Owner{Actor: item.Actor, Serial: &item.Serial}
	row, err := s.artifacts.StoredImage(s.ctx, item.ArtifactID, o)
	if err != nil {
		return err
	}
	if row.SHA256 != item.SHA256 || row.Serial != item.Serial || strings.HasSuffix(row.Name, ".directory") {
		return nil
	}
	r := request{actor: item.Actor, client: item.ClientID, ctx: s.ctx, data: object{"serial": item.Serial}}
	q := imagePreparationRequest(r, row)
	q.Action, q.RetryOf, q.RequestID = "accept", item.TaskID, "image-retry-"+item.TaskID
	// A missing response is not a reason to submit twice. Admission links
	// the new task in the original receipt even if the response is lost.
	_, err = s.launchImage(r, q, func(j *job) error { return j.preparation(row, o) })
	return err
}
