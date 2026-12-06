package postgres

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/driver/pgdriver"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

// RefreshChannel is NOTIFY'd to ask the watcher (on whichever replica
// holds the lease) to re-read the cluster registry now.
const RefreshChannel = "workflow_clusters_refresh"

// RequestRefresh NOTIFYs RefreshChannel.
func RequestRefresh(ctx context.Context, db *bun.DB) error {
	_, err := db.ExecContext(ctx, "SELECT pg_notify(?, '')", RefreshChannel)
	return err
}

// Listen forwards workflow_runs NOTIFYs to publish, and refresh requests
// to onRefresh, until ctx is done, reconnecting on failure. Every replica
// runs it, whichever holds the watcher lease.
func Listen(ctx context.Context, db *bun.DB, publish func(domain.RunEvent), onRefresh func(), log *slog.Logger) {
	backoff := time.Second
	for ctx.Err() == nil {
		ln := pgdriver.NewListener(db)
		if err := ln.Listen(ctx, RunsChannel, RefreshChannel); err != nil {
			log.Warn("LISTEN workflow_runs failed", "error", err)
			_ = ln.Close()
		} else {
			backoff = time.Second
			// pgdriver reconnects internally; the channel only closes when
			// the listener does, so close it on shutdown.
			stop := make(chan struct{})
			go func() {
				select {
				case <-ctx.Done():
					_ = ln.Close()
				case <-stop:
				}
			}()
			for n := range ln.Channel() {
				if n.Channel == RefreshChannel {
					onRefresh()
					continue
				}
				var ev domain.RunEvent
				if err := json.Unmarshal([]byte(n.Payload), &ev); err != nil {
					log.Warn("bad workflow_runs notification", "error", err)
					continue
				}
				publish(ev)
			}
			close(stop)
			_ = ln.Close()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}
