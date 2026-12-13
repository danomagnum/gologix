package gologix_tests

import (
	"encoding/binary"
	"errors"
	"fmt"
	"testing"

	"github.com/danomagnum/gologix"
)

type symbolEntry struct {
	id   uint32
	name string
}

// listSymbolPage sends one Get_Instance_Attribute_List for the symbol names starting at instance start.
func listSymbolPage(t *testing.T, client *gologix.Client, start uint32) ([]symbolEntry, gologix.CIPStatus) {
	t.Helper()
	path := []byte{0x20, 0x6B, 0x25, 0x00, byte(start), byte(start >> 8)}
	item, err := client.GenericCIPMessage(gologix.CIPService_GetInstanceAttributeList, path, []byte{1, 0, 1, 0}) // 1 attribute: name
	status := gologix.CIPStatus_OK
	if err != nil {
		var cipErr gologix.CIPStatusError
		if !errors.As(err, &cipErr) || item == nil {
			t.Fatalf("page at %d: %v", start, err)
		}
		status = cipErr.Status
	}
	data := item.Data[item.Pos:]
	var entries []symbolEntry
	for len(data) > 0 {
		if len(data) < 6 {
			t.Fatalf("page at %d: truncated entry % X", start, data)
		}
		id := binary.LittleEndian.Uint32(data)
		n := int(binary.LittleEndian.Uint16(data[4:]))
		if len(data) < 6+n {
			t.Fatalf("page at %d: truncated name % X", start, data)
		}
		entries = append(entries, symbolEntry{id, string(data[6 : 6+n])})
		data = data[6+n:]
	}
	return entries, status
}

// A tag list larger than one reply is paged with PartialTransfer and continues from the last instance + 1.
func TestServerSymbolListPartialTransfer(t *testing.T) {
	const n = 60
	base := &gologix.MapTagProvider{}
	ids := make(map[string]uint32, n)
	var want []symbolEntry
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("paged_tag_%02d", i)
		if err := base.TagWrite(name, int32(i)); err != nil {
			t.Fatal(err)
		}
		ids[name] = uint32(10*i + 5) // gaps the client must skip over
		want = append(want, symbolEntry{uint32(i + 1), name})
	}

	tests := []struct {
		name     string
		provider gologix.TagProvider
		id       func(i int) uint32
	}{
		{"name order IDs", base, func(i int) uint32 { return uint32(i + 1) }},
		{"provider IDs with gaps", instancedProvider{MapTagProvider: base, ids: ids}, func(i int) uint32 { return uint32(10*i + 5) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, client := startTestServer(t, tt.provider)

			var got []symbolEntry
			pages := 0
			for start := uint32(0); ; {
				entries, status := listSymbolPage(t, client, start)
				pages++
				if len(entries) == 0 {
					t.Fatalf("page %d at %d is empty (status 0x%02X)", pages, start, byte(status))
				}
				got = append(got, entries...)
				if status == gologix.CIPStatus_OK {
					break
				}
				if status != gologix.CIPStatus_PartialTransfer {
					t.Fatalf("page %d status 0x%02X, want 0x06 or 0x00", pages, byte(status))
				}
				start = entries[len(entries)-1].id + 1
				if pages > n {
					t.Fatalf("no final page after %d requests", pages)
				}
			}

			if pages < 2 {
				t.Fatalf("got all %d tags in one reply; want PartialTransfer paging", len(got))
			}
			if len(got) != n {
				t.Fatalf("got %d tags over %d pages, want %d", len(got), pages, n)
			}
			for i, e := range got {
				if e.name != want[i].name || e.id != tt.id(i) {
					t.Errorf("entry %d = %d %q, want %d %q", i, e.id, e.name, tt.id(i), want[i].name)
				}
			}
		})
	}
}
