package acd

// Structured text routines keep their source in Nameless.Dat, as a chain of
// unnamed records under the routine's comps object:
//
//	routine (comps)
//	  -> descriptor (nameless, parent = routine)
//	    -> aspect (nameless, parent = descriptor)
//	      -> index record (nameless, parent = aspect, and itself a parent)
//	        -> line records (nameless, parent = index record)
//
// From byte 22 an index record is a packed list of u32 line record ids in
// source order. A line record holds its text as an FF FE FF string.
type stDecoder struct {
	db      *database
	isIndex map[uint32]bool
}

func newSTDecoder(db *database) *stDecoder {
	d := &stDecoder{db: db, isIndex: map[uint32]bool{}}
	parents := map[uint32]bool{}
	for _, n := range db.nameless {
		parents[n.ParentID] = true
	}
	for id := range db.namelessByID {
		if parents[id] {
			d.isIndex[id] = true
		}
	}
	return d
}

// decode returns a routine's ordered ST lines, or nil if it has none.
func (d *stDecoder) decode(routine uint32) []string {
	var best []string
	for _, desc := range d.db.namelessChildren[routine] {
		for _, asp := range d.db.namelessChildren[desc] {
			for _, idx := range d.db.namelessChildren[asp] {
				if !d.isIndex[idx] {
					continue
				}
				lines := d.decodeIndex(idx)
				if len(lines) > len(best) {
					best = lines
				}
			}
		}
	}
	return best
}

func (d *stDecoder) decodeIndex(idx uint32) []string {
	rec := d.db.namelessByID[idx].Record
	kids := map[uint32]bool{}
	for _, k := range d.db.namelessChildren[idx] {
		kids[k] = true
	}
	var out []string
	seen := map[uint32]bool{}
	for off := 22; off+4 <= len(rec); off += 4 {
		id := u32(rec, off)
		if seen[id] {
			continue
		}
		seen[id] = true
		if !kids[id] {
			continue
		}
		line, ok := d.db.namelessByID[id]
		if !ok {
			continue
		}
		text, ok := findFFFEFF(line.Record)
		if !ok {
			continue
		}
		out = append(out, resolveRefs(text, d.db.name))
	}
	return out
}
