package acd

import (
	"fmt"
	"sort"
)

// regionEntry places a rung in a routine.
type regionEntry struct {
	ObjectID uint32 // rung (sbRegion) id
	ParentID uint32 // routine object id
	Order    uint32 // sort key within the routine
	Seq      uint32
}

// database is the decoded contents of an ACD's binary databases.
type database struct {
	comps    map[uint32]*compsRecord
	children map[uint32][]*compsRecord // by parent id, in Comps.Dat order

	rungs     map[uint32]string // sbRegion id -> rung text
	rungOrder []uint32          // sbRegion ids in file order
	regions   map[uint32][]regionEntry

	comments map[uint32][]comment // by parent key

	nameless         []namelessRecord
	namelessByID     map[uint32]*namelessRecord
	namelessChildren map[uint32][]uint32

	warnings []string
}

func (db *database) warnf(format string, args ...any) {
	db.warnings = append(db.warnings, fmt.Sprintf(format, args...))
}

func (db *database) name(id uint32) (string, bool) {
	if c, ok := db.comps[id]; ok {
		return c.Name, true
	}
	return "", false
}

// child returns the first child of parent with the given name.
func (db *database) child(parent uint32, name string) *compsRecord {
	for _, c := range db.children[parent] {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func loadDatabase(a *Archive) (*database, error) {
	db := &database{
		comps:            map[uint32]*compsRecord{},
		children:         map[uint32][]*compsRecord{},
		rungs:            map[uint32]string{},
		regions:          map[uint32][]regionEntry{},
		comments:         map[uint32][]comment{},
		namelessByID:     map[uint32]*namelessRecord{},
		namelessChildren: map[uint32][]uint32{},
	}

	read := func(name string, required bool) ([]datRecord, error) {
		data, err := a.File(name)
		if err != nil {
			if required {
				return nil, err
			}
			db.warnf("%s: %v", name, err)
			return nil, nil
		}
		recs, err := parseDat(data)
		if err != nil {
			if required && len(recs) == 0 {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			db.warnf("%s: %v (kept %d records)", name, err, len(recs))
		}
		return recs, nil
	}

	// Comps: when an object id appears twice, keep the larger record; the
	// smaller one is a partial copy.
	recs, err := read("Comps.Dat", true)
	if err != nil {
		return nil, err
	}
	for i, r := range recs {
		c, ok, err := parseComps(r)
		if err != nil {
			db.warnf("Comps.Dat record %d: %v", i, err)
			continue
		}
		if !ok {
			continue
		}
		c.order = i
		if old, dup := db.comps[c.ObjectID]; dup && len(old.Record) >= len(c.Record) {
			continue
		}
		cc := c
		db.comps[c.ObjectID] = &cc
	}
	for _, c := range db.comps {
		db.children[c.ParentID] = append(db.children[c.ParentID], c)
	}
	for _, kids := range db.children {
		sort.Slice(kids, func(i, j int) bool { return kids[i].order < kids[j].order })
	}

	recs, err = read("SbRegion.Dat", false)
	if err != nil {
		return nil, err
	}
	for _, r := range recs {
		if s, ok := parseSbRegion(r); ok {
			if _, dup := db.rungs[s.ID]; !dup {
				db.rungOrder = append(db.rungOrder, s.ID)
			}
			db.rungs[s.ID] = resolveRefs(s.Text, db.name)
		}
	}

	db.loadRegionMap()

	recs, err = read("Comments.Dat", false)
	if err != nil {
		return nil, err
	}
	for _, r := range recs {
		if c, ok := parseComment(r); ok {
			db.comments[c.Parent] = append(db.comments[c.Parent], c)
		}
	}

	recs, err = read("Nameless.Dat", false)
	if err != nil {
		return nil, err
	}
	for _, r := range recs {
		if n, ok := parseNameless(r); ok {
			db.nameless = append(db.nameless, n)
		}
	}
	for i := range db.nameless {
		n := &db.nameless[i]
		db.namelessByID[n.ObjectID] = n
		db.namelessChildren[n.ParentID] = append(db.namelessChildren[n.ParentID], n.ObjectID)
	}
	return db, nil
}

// loadRegionMap decodes the "Region Map" comps record, which lists which
// rungs belong to which routine and in what order. It is an array of 16 byte
// entries (u32 routine id, u32 order, u32 seq, u32 rung id) after a header
// whose size depends on the file version.
func (db *database) loadRegionMap() {
	var rec []byte
	for _, c := range db.children[0] {
		if c.Name == "Region Map" {
			rec = c.Record
			break
		}
	}
	if rec == nil || len(rec) == 0x4A {
		return
	}
	var start, entriesLen int
	allowTrailer := func(n int) bool { return n == 0 }
	switch {
	case len(rec) >= 78 && (int(u32(rec, 0x4A)) == len(rec)-0x4A || int(u32(rec, 0x4A)) == len(rec)-0x4E):
		// Comps records keep four bytes past their stored length, so the
		// length may count to either point.
		start = 0x4E
		entriesLen = int(u32(rec, 0x4A)) - 4
		if int(u32(rec, 0x4A)) == len(rec)-0x4E {
			entriesLen = len(rec) - start
		}
		allowTrailer = func(n int) bool { return n == 0 || n == 4 || n == 12 }
	case len(rec) >= 28 && (int(u32(rec, 0x18)) == len(rec)-0x1C || int(u32(rec, 0x18)) == len(rec)-0x18):
		start = 0x1C
		entriesLen = len(rec) - start
	case len(rec) >= 78:
		// The stored length is stale; find the entry alignment by matching
		// entries against known rung ids.
		start = db.findRegionAlignment(rec)
		if start < 0 {
			start = 0x4E
			db.warnf("Region Map: stored length does not match its size and entries could not be matched to rungs; some rungs may be missing")
		}
		entriesLen = len(rec) - start
		allowTrailer = func(int) bool { return true }
	default:
		db.warnf("Region Map: invalid length %d", len(rec))
		return
	}
	trailer := entriesLen % 16
	if !allowTrailer(trailer) {
		db.warnf("Region Map: invalid entry length")
		return
	}
	end := start + entriesLen - trailer
	if end > len(rec) {
		end = len(rec) - (len(rec)-start)%16
	}
	parents := map[uint32]bool{}
	for pos := start; pos+16 <= end; pos += 16 {
		e := regionEntry{
			ParentID: u32(rec, pos),
			Order:    u32(rec, pos+4),
			Seq:      u32(rec, pos+8),
			ObjectID: u32(rec, pos+12),
		}
		parents[e.ParentID] = true
		db.regions[e.ParentID] = append(db.regions[e.ParentID], e)
	}

	// A 12 byte trailer can be a final entry with its rung id cut off.
	// Recover it when exactly one unclaimed rung sits between its
	// neighbours in file order.
	if trailer == 12 && end+12 <= len(rec) && parents[u32(rec, end)] {
		e := regionEntry{ParentID: u32(rec, end), Order: u32(rec, end+4), Seq: u32(rec, end+8)}
		if id, ok := db.recoverTruncatedRung(e); ok {
			e.ObjectID = id
			db.regions[e.ParentID] = append(db.regions[e.ParentID], e)
		}
	}
	for _, es := range db.regions {
		sort.SliceStable(es, func(i, j int) bool { return es[i].Order < es[j].Order })
	}
}

func (db *database) findRegionAlignment(rec []byte) int {
	if len(db.rungs) == 0 {
		return -1
	}
	best, bestHits := -1, 0
	bestRatio := 0.0
	limit := len(rec) - 16
	if limit > 512 {
		limit = 512
	}
	for off := 0; off < limit; off++ {
		hits, total := 0, 0
		for pos := off; pos+16 <= len(rec); pos += 16 {
			total++
			if _, ok := db.rungs[u32(rec, pos+12)]; ok {
				hits++
			}
		}
		if total < 3 {
			continue
		}
		ratio := float64(hits) / float64(total)
		if ratio > bestRatio || (ratio == bestRatio && hits > bestHits) {
			best, bestRatio, bestHits = off, ratio, hits
		}
	}
	if best >= 0 && bestRatio >= 0.8 && bestHits >= 3 {
		return best
	}
	return -1
}

func (db *database) recoverTruncatedRung(e regionEntry) (uint32, bool) {
	pos := map[uint32]int{}
	for i, id := range db.rungOrder {
		pos[id] = i
	}
	claimed := map[uint32]bool{}
	for _, es := range db.regions {
		for _, x := range es {
			claimed[x.ObjectID] = true
		}
	}
	prev, next := -1, len(db.rungOrder)
	for _, x := range db.regions[e.ParentID] {
		if x.Seq == e.Seq-1 {
			if p, ok := pos[x.ObjectID]; ok {
				prev = p
			}
		}
		if x.Seq == e.Seq+1 {
			if p, ok := pos[x.ObjectID]; ok {
				next = p
			}
		}
	}
	var cand []uint32
	for i := prev + 1; i < next; i++ {
		if id := db.rungOrder[i]; !claimed[id] {
			cand = append(cand, id)
		}
	}
	if len(cand) == 1 {
		return cand[0], true
	}
	if len(cand) > 1 {
		name, _ := db.name(e.ParentID)
		db.warnf("routine %q: a truncated region map entry (seq %d) could be any of %d rungs; that rung is missing", name, e.Seq, len(cand))
	}
	return 0, false
}
