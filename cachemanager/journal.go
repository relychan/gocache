package cachemanager

import "maps"

// maxJournalKeys limits the memory of the journal. The whole store is cleared if there are more keys.
const maxJournalKeys = 10_000

// journal records keys whose latest write did not reach the store, so the store may hold stale values of them.
// Versions tell whether a key was recorded again while it was being removed. It is not safe for concurrent use.
type journal struct {
	version uint64
	keys    map[string]uint64
	// all is not zero if every key in the store may be stale.
	all uint64
}

func (j *journal) add(key string) {
	j.version++

	if j.keys == nil {
		j.keys = map[string]uint64{}
	}

	j.keys[key] = j.version

	if len(j.keys) > maxJournalKeys {
		j.addAll()
	}
}

func (j *journal) addAll() {
	j.version++
	j.all = j.version
	j.keys = nil
}

func (j *journal) isEmpty() bool {
	return j.all == 0 && len(j.keys) == 0
}

// remove the key unless it was recorded again after the version.
func (j *journal) remove(key string, version uint64) {
	if j.keys[key] == version {
		delete(j.keys, key)
	}
}

func (j *journal) removeAll(version uint64) {
	if j.all == version {
		j.all = 0
	}
}

func (j *journal) snapshot() (map[string]uint64, uint64) {
	return maps.Clone(j.keys), j.all
}
