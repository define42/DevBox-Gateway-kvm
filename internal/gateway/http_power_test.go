package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"
)

type slowPowerBackend struct{ *adminTestBackend }

func (b *slowPowerBackend) Start(ctx context.Context, owner, id string) error {
	time.Sleep(125 * time.Second)
	if err := ctx.Err(); err != nil {
		return err
	}

	return b.webBackend.Start(ctx, owner, id)
}

func (b *slowPowerBackend) Stop(ctx context.Context, owner, id string) error {
	time.Sleep(125 * time.Second)
	if err := ctx.Err(); err != nil {
		return err
	}

	return b.webBackend.Stop(ctx, owner, id)
}

func TestDashboardPowerActionsExtendHTTPDeadlines(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"/vms/mine/start", "/vms/mine/stop", "/admin/vms/foreign/start", "/admin/vms/foreign/stop",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s, base, raw, sess := adminFixture(t)
				s.config.Backend = &slowPowerBackend{base}
				r := creationRequest(t, raw, sess.csrf)
				r.URL.Path = path
				w := &creationDeadlineWriter{
					ResponseRecorder: httptest.NewRecorder(),
					deadline:         time.Now().Add(ordinaryHTTPTimeout),
				}
				s.routes().ServeHTTP(w, r)
				if w.Code != http.StatusSeeOther || len(base.calls) != 1 || !time.Now().Before(w.deadline) {
					t.Fatalf("power action failed: status=%d calls=%v remaining=%v", w.Code, base.calls, time.Until(w.deadline))
				}
			})
		})
	}
}

func TestDashboardPowerActionUsesManagerWaits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		manager := newTestManager(t, "graceful")
		manager.config.StartTimeout = 5 * time.Minute
		manager.config.StopTimeout = 9 * time.Minute
		vm := createManagerVM(t, manager, "alice", "deadline")
		s, _, raw, sess := adminFixture(t)
		s.config.Backend = manager
		// Hold the VM mutation lock to observe cancellation without starting a worker.
		if err := manager.vms[vm.ID].lock(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer manager.vms[vm.ID].unlock()
		for _, tc := range []struct {
			action       string
			parent, want time.Duration
		}{
			{action: "start", want: manager.config.StartTimeout + ordinaryHTTPTimeout},
			{action: "stop", want: manager.config.StopTimeout + ordinaryHTTPTimeout},
			{action: "stop", parent: time.Minute, want: time.Minute},
		} {
			r := creationRequest(t, raw, sess.csrf)
			r.URL.Path = "/vms/" + vm.ID + "/" + tc.action
			if tc.parent != 0 {
				ctx, cancel := context.WithTimeout(r.Context(), tc.parent)
				defer cancel()
				r = r.WithContext(ctx)
			}
			w := &creationDeadlineWriter{ResponseRecorder: httptest.NewRecorder()}
			started := time.Now()
			s.routes().ServeHTTP(w, r)
			if w.Code != http.StatusRequestTimeout || time.Since(started) != tc.want || !w.deadline.Equal(started.Add(tc.want)) {
				t.Fatalf("%s: status=%d after %v, write deadline +%v; want %v",
					tc.action, w.Code, time.Since(started), w.deadline.Sub(started), tc.want)
			}
		}
	})
}
