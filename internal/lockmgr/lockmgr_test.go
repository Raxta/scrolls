package lockmgr

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLockAllExcludesProjectAndEntityWriters(t *testing.T) {
	lm := New()
	var wg sync.WaitGroup
	var project, entity int
	const n = 100
	for range n {
		wg.Go(func() {
			release := lm.LockProject("demo")
			defer release()
			nested := lm.LockEntity("demo:doc:docs/guide")
			project++
			nested()
		})
		wg.Go(func() {
			release := lm.LockEntity("other:doc:docs/reference")
			entity++
			release()
		})
		wg.Go(func() {
			release := lm.LockAll()
			project++
			entity++
			release()
			release()
		})
	}
	wg.Wait()
	if project != 2*n || entity != 2*n {
		t.Fatalf("lost writes: project=%d, entity=%d", project, entity)
	}
}

func TestLockProjectSerializesSameProject(t *testing.T) {
	lm := New()
	const workers = 16
	const iterations = 100

	var counter int
	var active int32
	var maxActive int32
	var wg sync.WaitGroup

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				unlock := lm.LockProject("scrolls")
				cur := atomic.AddInt32(&active, 1)
				if cur > atomic.LoadInt32(&maxActive) {
					atomic.StoreInt32(&maxActive, cur)
				}
				counter++
				atomic.AddInt32(&active, -1)
				unlock()
			}
		}()
	}

	wg.Wait()

	if counter != workers*iterations {
		t.Fatalf("counter = %d, want %d", counter, workers*iterations)
	}
	if maxActive != 1 {
		t.Fatalf("max concurrent holders = %d, want 1", maxActive)
	}

	projects, entities := lm.ActiveLocks()
	if projects != 0 || entities != 0 {
		t.Fatalf("expected all locks cleaned up, got projects=%d entities=%d", projects, entities)
	}
}

func TestLockEntityAllowsParallelDifferentEntities(t *testing.T) {
	lm := New()

	enteredA := make(chan struct{})
	enteredB := make(chan struct{})
	release := make(chan struct{})

	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		unlock := lm.LockEntity("scrolls:ticket:SCROLLS-001")
		defer unlock()
		close(enteredA)
		<-release
	}()

	go func() {
		defer wg.Done()
		unlock := lm.LockEntity("scrolls:ticket:SCROLLS-002")
		defer unlock()
		close(enteredB)
		<-release
	}()

	select {
	case <-enteredA:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for entity A")
	}

	select {
	case <-enteredB:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for entity B; different entities should not block each other")
	}

	close(release)
	wg.Wait()

	projects, entities := lm.ActiveLocks()
	if projects != 0 || entities != 0 {
		t.Fatalf("expected cleanup, got projects=%d entities=%d", projects, entities)
	}
}

func TestUnlockIsIdempotent(t *testing.T) {
	lm := New()

	unlockP := lm.LockProject("scrolls")
	unlockP()
	unlockP() // must not panic or corrupt refcount

	unlockE := lm.LockEntity("scrolls:adr:ADR-001")
	unlockE()
	unlockE()

	unlockPE := lm.LockProjectAndEntity("scrolls", "scrolls:adr:ADR-001")
	unlockPE()
	unlockPE()

	projects, entities := lm.ActiveLocks()
	if projects != 0 || entities != 0 {
		t.Fatalf("expected 0 active locks, got projects=%d entities=%d", projects, entities)
	}
}

func TestLockProjectAndEntityHierarchyConcurrent(t *testing.T) {
	lm := New()
	const workers = 12
	const iterations = 50

	var sharedProjectState int
	var sharedEntityState int
	var wg sync.WaitGroup

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				if id%2 == 0 {
					unlock := lm.LockProjectAndEntity("scrolls", "scrolls:adr:ADR-001")
					sharedProjectState++
					sharedEntityState++
					unlock()
				} else {
					unlock := lm.LockEntity("scrolls:adr:ADR-001")
					sharedEntityState++
					unlock()
				}
			}
		}(i)
	}

	wg.Wait()

	wantProject := (workers / 2) * iterations
	wantEntity := workers * iterations
	if sharedProjectState != wantProject {
		t.Fatalf("sharedProjectState = %d, want %d", sharedProjectState, wantProject)
	}
	if sharedEntityState != wantEntity {
		t.Fatalf("sharedEntityState = %d, want %d", sharedEntityState, wantEntity)
	}

	projects, entities := lm.ActiveLocks()
	if projects != 0 || entities != 0 {
		t.Fatalf("expected 0 active locks, got projects=%d entities=%d", projects, entities)
	}
}

func TestLockEntitiesDeterministicOrderNoDeadlock(t *testing.T) {
	lm := New()
	const workers = 16
	const iterations = 50

	var total int
	var wg sync.WaitGroup

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				var unlock func()
				if id%2 == 0 {
					unlock = lm.LockEntities(
						"scrolls:adr:ADR-002",
						"scrolls:adr:ADR-001",
						"scrolls:adr:ADR-002", // duplicate
					)
				} else {
					unlock = lm.LockEntities(
						"scrolls:adr:ADR-001",
						"scrolls:adr:ADR-002",
					)
				}
				total++
				unlock()
			}
		}(i)
	}

	wg.Wait()

	if total != workers*iterations {
		t.Fatalf("total = %d, want %d", total, workers*iterations)
	}
	projects, entities := lm.ActiveLocks()
	if projects != 0 || entities != 0 {
		t.Fatalf("expected 0 active locks, got projects=%d entities=%d", projects, entities)
	}
}
