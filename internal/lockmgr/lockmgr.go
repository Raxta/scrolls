package lockmgr

import (
	"sort"
	"sync"
)

type lockEntry struct {
	mu   sync.Mutex
	refs int
}

// Manager provides hierarchical in-memory mutexes following the global lock order:
//
//	projectMutex(projectID) -> entityMutex(entityUID)
//
// Unused lock entries are automatically garbage-collected via reference counting
// once no goroutines hold or wait on them.
type Manager struct {
	mu       sync.Mutex
	idle     *sync.Cond
	projects map[string]*lockEntry
	entities map[string]*lockEntry
}

// New creates a new hierarchical lock Manager.
func New() *Manager {
	m := &Manager{
		projects: make(map[string]*lockEntry),
		entities: make(map[string]*lockEntry),
	}
	m.idle = sync.NewCond(&m.mu)
	return m
}

// LockAll excludes all writers, including those that take only an entity
// lock or create a new project. Wait for nested acquisitions to drain before
// holding the table mutex. The caller must not acquire narrower locks.
func (m *Manager) LockAll() func() {
	m.mu.Lock()
	for len(m.projects)+len(m.entities) != 0 {
		m.idle.Wait()
	}
	return sync.OnceFunc(m.mu.Unlock)
}

// LockProject acquires the project-level mutex for projectID and returns an
// idempotent unlock function. Project locks must always be acquired before any
// entity locks.
func (m *Manager) LockProject(projectID string) func() {
	return m.acquire(m.projects, projectID)
}

// LockEntity acquires the entity-level mutex for entityUID and returns an
// idempotent unlock function.
func (m *Manager) LockEntity(entityUID string) func() {
	return m.acquire(m.entities, entityUID)
}

// LockProjectAndEntity acquires the project-level mutex first and the entity-level
// mutex second, enforcing the canonical hierarchy (projectMutex -> entityMutex).
// The returned unlock function releases them in reverse order (entity, then project)
// and is safe to call multiple times.
func (m *Manager) LockProjectAndEntity(projectID, entityUID string) func() {
	unlockProject := m.LockProject(projectID)
	unlockEntity := m.LockEntity(entityUID)

	var once sync.Once
	return func() {
		once.Do(func() {
			unlockEntity()
			unlockProject()
		})
	}
}

// LockEntities acquires multiple entity mutexes in deterministic lexicographical
// order (deduplicating identical UIDs) to prevent deadlocks. The returned unlock
// function releases all locks in reverse order and is safe to call multiple times.
func (m *Manager) LockEntities(entityUIDs ...string) func() {
	if len(entityUIDs) == 0 {
		return func() {}
	}

	sorted := make([]string, len(entityUIDs))
	copy(sorted, entityUIDs)
	sort.Strings(sorted)

	unique := sorted[:0]
	for _, uid := range sorted {
		if len(unique) == 0 || unique[len(unique)-1] != uid {
			unique = append(unique, uid)
		}
	}

	unlocks := make([]func(), 0, len(unique))
	for _, uid := range unique {
		unlocks = append(unlocks, m.LockEntity(uid))
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			for i := len(unlocks) - 1; i >= 0; i-- {
				unlocks[i]()
			}
		})
	}
}

// ActiveLocks returns the current number of tracked project and entity lock entries.
// Primarily intended for diagnostics and tests.
func (m *Manager) ActiveLocks() (projects int, entities int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.projects), len(m.entities)
}

func (m *Manager) acquire(table map[string]*lockEntry, key string) func() {
	m.mu.Lock()
	entry, ok := table[key]
	if !ok {
		entry = &lockEntry{}
		table[key] = entry
	}
	entry.refs++
	m.mu.Unlock()

	entry.mu.Lock()

	var once sync.Once
	return func() {
		once.Do(func() {
			entry.mu.Unlock()

			m.mu.Lock()
			entry.refs--
			if entry.refs == 0 {
				delete(table, key)
				if len(m.projects)+len(m.entities) == 0 {
					m.idle.Broadcast()
				}
			}
			m.mu.Unlock()
		})
	}
}
