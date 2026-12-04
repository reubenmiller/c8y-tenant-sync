package main

import (
	"bytes"
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The application is created by the first target which needs it; the other
// targets wait for its self link instead of creating it again
func TestEnsureAppSelfLinkRunsOnceAcrossTargets(t *testing.T) {
	root := &Syncer{}
	var calls atomic.Int32
	var wg sync.WaitGroup
	links := make([]string, 20)
	for i := range links {
		view := root.forTarget(&Target{TenantID: "t" + string(rune('a'+i))})
		wg.Add(1)
		go func() {
			defer wg.Done()
			link, ok := view.ensureAppSelfLink("my-app", func() (string, bool) {
				calls.Add(1)
				time.Sleep(20 * time.Millisecond)
				return view.cacheAppSelfLink("my-app", "https://example/app/1"), true
			})
			assert.True(t, ok)
			links[i] = link
		}()
	}
	wg.Wait()
	assert.Equal(t, int32(1), calls.Load())
	for _, link := range links {
		assert.Equal(t, "https://example/app/1", link)
	}
	link, ok := root.appSelfLink("my-app")
	assert.True(t, ok)
	assert.Equal(t, "https://example/app/1", link)
}

// A failed creation is not cached: the next target tries again, as it does
// when the targets are applied in turn
func TestEnsureAppSelfLinkRetriesAfterFailure(t *testing.T) {
	s := &Syncer{}
	var calls int
	create := func() (string, bool) {
		calls++
		if calls == 1 {
			return "", false
		}
		return s.cacheAppSelfLink("my-app", "link"), true
	}
	_, ok := s.forTarget(&Target{TenantID: "t1"}).ensureAppSelfLink("my-app", create)
	assert.False(t, ok)
	link, ok := s.forTarget(&Target{TenantID: "t2"}).ensureAppSelfLink("my-app", create)
	assert.True(t, ok)
	assert.Equal(t, "link", link)
	_, _ = s.forTarget(&Target{TenantID: "t3"}).ensureAppSelfLink("my-app", create)
	assert.Equal(t, 2, calls)
}

// The work of a "done once" key runs once, and every caller returns only
// once the work has ended, so it can rely on it (e.g. an uploaded extension)
func TestOnceForKeyRunsOnceAndWaits(t *testing.T) {
	root := &Syncer{}
	var calls atomic.Int32
	var finished atomic.Bool
	var wg sync.WaitGroup
	for i := range 20 {
		view := root.forTarget(&Target{TenantID: "t" + string(rune('a'+i))})
		wg.Add(1)
		go func() {
			defer wg.Done()
			view.onceForKey("extension", "my-plugin", func(r *Syncer) *map[string]bool { return &r.extensionsDone }, func() {
				calls.Add(1)
				time.Sleep(20 * time.Millisecond)
				finished.Store(true)
			})
			assert.True(t, finished.Load(), "returned before the work ended")
		}()
	}
	wg.Wait()
	assert.Equal(t, int32(1), calls.Load())
	assert.True(t, root.extensionsDone["my-plugin"])

	// Resetting the set (as a retry does) runs the work again
	root.extensionsDone = nil
	root.onceForKey("extension", "my-plugin", func(r *Syncer) *map[string]bool { return &r.extensionsDone }, func() {
		calls.Add(1)
	})
	assert.Equal(t, int32(2), calls.Load())
}

// Concurrent targets read the tenant running the sync and its subscriptions
// once
func TestSharedReadsRunOnceAcrossTargets(t *testing.T) {
	f := newFakeC8y(t)
	f.Handle("GET /tenant/currentTenant", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		writeJSON(w, http.StatusOK, map[string]any{"name": "t123"})
	})
	f.Handle("GET /tenant/tenants/t200/applications", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		writeJSON(w, http.StatusOK, map[string]any{"references": []any{
			map[string]any{"application": map[string]any{"id": "1", "name": "cockpit", "type": "HOSTED"}},
		}})
	})
	f.Handle("GET /features/my-feature/by-tenant", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		writeJSON(w, http.StatusOK, []any{map[string]any{"tenantId": "t200", "active": true}})
	})
	root := newFakeSyncer(t, f)

	var wg sync.WaitGroup
	for i := range 10 {
		view := root.forTarget(&Target{TenantID: "t" + string(rune('a'+i))})
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := context.Background()
			assert.Equal(t, "t123", view.baseTenant(ctx))
			subs, known := view.tenantSubscriptions(ctx, "t200", false)
			assert.True(t, known)
			_, found := subs.find("cockpit", "")
			assert.True(t, found)
			view.featureOverride(ctx, "my-feature", "t200")
		}()
	}
	wg.Wait()
	assert.Len(t, f.Requests(http.MethodGet, "/tenant/currentTenant"), 1)
	assert.Len(t, f.Requests(http.MethodGet, "/tenant/tenants/t200/applications"), 1)
	assert.Len(t, f.Requests(http.MethodGet, "/features/my-feature"), 1)
	assert.Equal(t, "t123", root.baseTenantID)
}

// Each view has its own per-target fields and output, and records into the
// Results of the root
func TestForTargetViewsHaveTheirOwnTargetState(t *testing.T) {
	root := &Syncer{multiTarget: true}
	root.cacheAppSelfLink("shared-app", "link")
	targetA, targetB := &Target{TenantID: "t1"}, &Target{TenantID: "t2"}
	var outA, outB bytes.Buffer
	a, b := root.forTarget(targetA), root.forTarget(targetB)
	a.out, b.out = &outA, &outB

	assert.Same(t, targetA, a.activeTarget)
	assert.Same(t, targetB, b.activeTarget)
	assert.Nil(t, root.activeTarget)

	a.roleDeletes = append(a.roleDeletes, roleDelete{})
	a.dryRunPending = &dryRunPending{}
	assert.Empty(t, b.roleDeletes)
	assert.Nil(t, b.dryRunPending)
	assert.Empty(t, root.roleDeletes)

	// The run-wide state is shared
	link, ok := b.appSelfLink("shared-app")
	assert.True(t, ok)
	assert.Equal(t, "link", link)
	b.setAppOwner("shared-app", "t123")
	assert.Equal(t, "t123", a.appOwner("shared-app"))

	var wg sync.WaitGroup
	for _, view := range []*Syncer{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				view.record(SectionUsers, "user", ActionUnchanged, "", nil)
			}
		}()
	}
	wg.Wait()

	require.Len(t, root.Results, 100)
	counts := map[string]int{}
	for _, result := range root.Results {
		counts[result.Tenant]++
	}
	assert.Equal(t, map[string]int{"t1": 50, "t2": 50}, counts)
	assert.Equal(t, 50, bytes.Count(outA.Bytes(), []byte("t1: user")))
	assert.NotContains(t, outA.String(), "t2: user")
	assert.Equal(t, 50, bytes.Count(outB.Bytes(), []byte("t2: user")))
	assert.Empty(t, a.Results, "views record into the root")
}

// The result line printed to a view's writer matches the console format
func TestRecordPrintsToTheTargetOutput(t *testing.T) {
	var out bytes.Buffer
	view := (&Syncer{}).forTarget(&Target{TenantID: "t1"})
	view.out = &out
	view.record(SectionUsers, "alice", ActionCreated, "detail", nil)
	assert.Equal(t, "  ✚ [users] alice (created): detail\n", out.String())
}
