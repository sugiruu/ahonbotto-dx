package media

type charge struct {
	guild string
	bytes int64
}

// cacheQuota is protected by Service.cacheMu. Each key has one charge,
// shared by all readers. A pending writer reserves its worst-case size.
type cacheQuota struct {
	globalLimit, guildLimit int64
	total                   int64
	guilds                  map[string]int64
	entries                 map[string]charge
}

func newCacheQuota(maxBytes int64) cacheQuota {
	// Cap before multiplying, including when callers supply a very large limit.
	unit := min(maxBytes, 128<<20)
	return cacheQuota{
		globalLimit: 16 * unit, guildLimit: 4 * unit,
		guilds: make(map[string]int64), entries: make(map[string]charge),
	}
}

func (q *cacheQuota) reserve(key, guild string, size int64) bool {
	if size > q.globalLimit-q.total || size > q.guildLimit-q.guilds[guild] {
		return false
	}
	q.entries[key] = charge{guild, size}
	q.total += size
	q.guilds[guild] += size
	return true
}

// shrink returns unused bytes after publication, or the entire charge
// once a file has been removed and its last descriptor has closed.
func (q *cacheQuota) shrink(key string, size int64) {
	c, ok := q.entries[key]
	if !ok {
		return
	}
	delta := c.bytes - size
	q.total -= delta
	q.guilds[c.guild] -= delta
	if q.guilds[c.guild] == 0 {
		delete(q.guilds, c.guild)
	}
	if size == 0 {
		delete(q.entries, key)
	} else {
		q.entries[key] = charge{c.guild, size}
	}
}
