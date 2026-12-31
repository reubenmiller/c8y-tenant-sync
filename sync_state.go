package main

import (
	"io"
	"os"
	"sync"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/jsonmodels"
)

// targetRun holds the fields of a Syncer which belong to the target being
// applied. Each target is applied by its own view of the Syncer (see
// forTarget), which starts with fresh copies of them.
type targetRun struct {
	// activeTarget is the tenant currently being applied
	activeTarget *Target
	// dryRunPending holds the objects a dry run would create in the active
	// target, so later sections can refer to them (reset per target)
	dryRunPending *dryRunPending
	// roleDeletes are the inventory roles with state absent which the
	// inventoryRoles section found; they are deleted after the users section
	// (reset per target)
	roleDeletes []roleDelete
	// globalRoleDeletes are the global roles with state absent which the
	// globalRoles section found; they are deleted after the inventory roles
	// (reset per target)
	globalRoleDeletes []globalRoleDelete
	// deviceGroupDeletes are the device groups with state absent which the
	// deviceGroups section found; they are deleted last (reset per target)
	deviceGroupDeletes []deviceGroupDelete

	// out is where the output of the target is printed (nil: os.Stdout)
	out io.Writer
	// lastResult is the index in Results of the result this view recorded
	// last (guarded by the run lock)
	lastResult int
	// targetCatalog, when set, is the extension catalog of the target
	// tenant, which the applications owned by the target use instead of the
	// catalog of the tenant running the sync
	targetCatalog *extensionCatalogCache
	// progress receives the sections the target starts and its end (nil:
	// not followed)
	progress *targetProgress
}

// extensionCatalogCache is a cached extension catalog (plugins is nil when
// it was not read yet, or changed since)
type extensionCatalogCache struct {
	plugins []jsonmodels.UIPlugin
}

// runCaches are the caches of a run and the work done once per run (not once
// per target). Only the copy of the root Syncer is used, read and written
// with the run lock held (see Syncer.locked and runState.once).
type runCaches struct {
	// appSelfLinks caches application self links by name so create/upload
	// only happens once when applying to multiple tenants
	appSelfLinks map[string]string
	// appOwners caches the owner tenant of applications by name
	appOwners map[string]string
	// appRenames holds the former name of the web applications renamed in
	// this run (by the cache key of their self link)
	appRenames map[string]string
	// extensionsDone and appExtensionsDone hold the extensions uploaded and
	// the applications whose extensions were installed, which happens once
	// per run in the tenant running the sync (not once per target)
	extensionsDone    map[string]bool
	appExtensionsDone map[string]bool
	// extensionCache is the catalog of the extensions the tenant can install
	// (nil: not read yet, or changed since)
	extensionCache []jsonmodels.UIPlugin
	// subscriptionCache caches the subscribed applications by tenant ID
	subscriptionCache map[string]subscriptions
	// baseTenantID is the tenant of the credentials running the sync
	baseTenantID string
	// baseTenantIsParent is whether that tenant can have subtenants (nil:
	// not read yet)
	baseTenantIsParent *bool
	// featureOverrides caches the per-tenant feature toggle overrides by
	// feature key (tenant ID -> active)
	featureOverrides map[string]map[string]bool
	// createdTenants are the IDs of the child tenants created in this run by
	// domain (lower case)
	createdTenants map[string]string
	// microserviceWaits are the uploaded microservices to wait for, by
	// name (once per run, not per target)
	microserviceWaits map[string]*microserviceWait
}

// runState is the state which the root Syncer of a run and its per-target
// views share. It is only referenced by pointer, so its lock is never
// copied.
type runState struct {
	// mu guards Results, the printed output, the runCaches of root and the
	// fields below
	mu sync.Mutex
	// root is the Syncer whose Results and runCaches the views share
	root *Syncer
	// pending holds the keyed-once operations in progress by key; the
	// channel is closed when the operation ends
	pending map[string]chan struct{}
	// catalogGeneration counts the invalidations of the extension catalog,
	// so a catalog read while it was invalidated is not cached
	catalogGeneration int
	// timings are the elapsed times of the targets and their sections, in
	// the order the targets started (summed over the attempts of the run)
	timings []*TargetTiming
	// failures holds the errors of the targets of a run with ContinueOnError (it
	// has its own lock)
	failures targetFailures

	// outMu serializes the writes to the output of the run while targets
	// are applied at the same time (grouped blocks, prefixed lines and
	// progress messages)
	outMu sync.Mutex
}

// runStateInit guards the creation of the run state of a Syncer, which
// happens on first use so a zero Syncer works
var runStateInit sync.Mutex

// state returns the run state of the Syncer, creating it on first use (the
// Syncer becomes the root of the run)
func (s *Syncer) state() *runState {
	runStateInit.Lock()
	defer runStateInit.Unlock()
	if s.run == nil {
		s.run = &runState{root: s}
	}
	return s.run
}

// shared returns the root Syncer, which holds the Results and the runCaches
// of the run. Its run-wide fields are only read and written with the run
// lock held.
func (s *Syncer) shared() *Syncer {
	return s.state().root
}

// locked runs fn with the run lock held, passing the root Syncer
func (s *Syncer) locked(fn func(root *Syncer)) {
	st := s.state()
	st.mu.Lock()
	defer st.mu.Unlock()
	fn(st.root)
}

// forTarget returns the view of the Syncer which applies one target. The
// view shares the configuration, the client and the run state (results,
// caches and work done once per run) with s, and has its own fresh
// per-target fields. With the targets applied in turn, applying them through
// their views behaves as applying them with s itself.
func (s *Syncer) forTarget(target *Target) *Syncer {
	st := s.state()
	st.mu.Lock()
	view := *s
	st.mu.Unlock()
	view.run = st
	view.targetRun = targetRun{activeTarget: target, out: s.out}
	// The run-wide fields live on the root only: the copies are cleared so
	// nothing reads them by mistake
	view.Results = nil
	view.lastAttempt = nil
	view.runCaches = runCaches{}
	return &view
}

// output returns the writer the output of the target is printed to
func (s *Syncer) output() io.Writer {
	if s.out != nil {
		return s.out
	}
	// Read on every call: os.Stdout may be replaced (see RedactStdio)
	return os.Stdout
}

// once runs fn for key unless done reports the work as done. Callers with
// the same key are serialized: while fn runs, the other callers wait for it
// to end and then check done again, so a failed fn (which leaves done
// false) is tried again by the next caller, as it would be when the callers
// came one after the other. done is called with the run lock held; fn
// without it.
func (st *runState) once(key string, done func() bool, fn func()) {
	for {
		st.mu.Lock()
		if running, busy := st.pending[key]; busy {
			st.mu.Unlock()
			<-running
			continue
		}
		if done() {
			st.mu.Unlock()
			return
		}
		running := make(chan struct{})
		if st.pending == nil {
			st.pending = map[string]chan struct{}{}
		}
		st.pending[key] = running
		st.mu.Unlock()

		func() {
			defer func() {
				st.mu.Lock()
				delete(st.pending, key)
				st.mu.Unlock()
				close(running)
			}()
			fn()
		}()
		return
	}
}

// appSelfLink returns the cached self link of an application
func (s *Syncer) appSelfLink(name string) (selfLink string, ok bool) {
	s.locked(func(root *Syncer) { selfLink, ok = root.appSelfLinks[name] })
	return selfLink, ok
}

// ensureAppSelfLink returns the cached self link of an application, or runs
// create once for the name to create (or look up) the application. create
// caches the self link on success (cacheAppSelfLink); while it runs, other
// callers for the same name wait for it.
func (s *Syncer) ensureAppSelfLink(name string, create func() (string, bool)) (selfLink string, ok bool) {
	root := s.shared()
	s.state().once("application\x00"+name, func() bool {
		selfLink, ok = root.appSelfLinks[name]
		return ok
	}, func() {
		selfLink, ok = create()
	})
	return selfLink, ok
}

// appOwner returns the cached owner tenant of an application
func (s *Syncer) appOwner(name string) (owner string) {
	s.locked(func(root *Syncer) { owner = root.appOwners[name] })
	return owner
}

// setAppOwner caches the owner tenant of an application
func (s *Syncer) setAppOwner(name, owner string) {
	s.locked(func(root *Syncer) {
		if root.appOwners == nil {
			root.appOwners = map[string]string{}
		}
		root.appOwners[name] = owner
	})
}

// appRename returns the former name of a web application renamed in this
// run (by the cache key of its self link)
func (s *Syncer) appRename(key string) (renamedFrom string) {
	s.locked(func(root *Syncer) { renamedFrom = root.appRenames[key] })
	return renamedFrom
}

// setAppRename records the former name of a web application renamed in this
// run
func (s *Syncer) setAppRename(key, renamedFrom string) {
	s.locked(func(root *Syncer) {
		if root.appRenames == nil {
			root.appRenames = map[string]string{}
		}
		root.appRenames[key] = renamedFrom
	})
}

// onceForKey runs fn once per run for a key of a "done" set (extensionsDone
// or appExtensionsDone of the root, selected by doneSet). The key is marked
// done before fn runs, so a failed fn is not tried again; callers for the
// same key wait until fn ends, so they can rely on its work.
func (s *Syncer) onceForKey(kind, key string, doneSet func(root *Syncer) *map[string]bool, fn func()) {
	st := s.state()
	st.once(kind+"\x00"+key, func() bool {
		set := doneSet(st.root)
		if (*set)[key] {
			return true
		}
		if *set == nil {
			*set = map[string]bool{}
		}
		// Claimed: the key is done for every later caller, which waits
		// for fn first since the operation is pending
		(*set)[key] = true
		return false
	}, fn)
}

// cachedSubscriptions returns the cached subscriptions of a tenant
func (s *Syncer) cachedSubscriptions(tenantID string) (subs subscriptions, ok bool) {
	s.locked(func(root *Syncer) { subs, ok = root.subscriptionCache[tenantID] })
	return subs, ok
}

// dropSubscriptions forgets the cached subscriptions of a tenant, so they
// are read again
func (s *Syncer) dropSubscriptions(tenantID string) {
	s.locked(func(root *Syncer) { delete(root.subscriptionCache, tenantID) })
}

// knownBaseTenant returns the tenant running the sync when it is known
// already ("" otherwise), without reading it
func (s *Syncer) knownBaseTenant() (tenantID string) {
	s.locked(func(root *Syncer) { tenantID = root.baseTenantID })
	return tenantID
}

// setBaseTenant records the tenant running the sync, unless it is known
func (s *Syncer) setBaseTenant(tenantID string) {
	s.locked(func(root *Syncer) {
		if root.baseTenantID == "" {
			root.baseTenantID = tenantID
		}
	})
}

// createdTenant returns the ID of the child tenant created in this run for a
// domain (lower case), if any
func (s *Syncer) createdTenant(domain string) (tenantID string) {
	s.locked(func(root *Syncer) { tenantID = root.createdTenants[domain] })
	return tenantID
}

// setCreatedTenant records a child tenant created in this run by domain
// (lower case)
func (s *Syncer) setCreatedTenant(domain, tenantID string) {
	s.locked(func(root *Syncer) {
		if root.createdTenants == nil {
			root.createdTenants = map[string]string{}
		}
		root.createdTenants[domain] = tenantID
	})
}

// invalidateExtensionCatalog drops the cached extension catalog (of the
// target, while one is in use), so it is read again
func (s *Syncer) invalidateExtensionCatalog() {
	if s.targetCatalog != nil {
		s.targetCatalog.plugins = nil
		return
	}
	st := s.state()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.root.extensionCache = nil
	st.catalogGeneration++
}
