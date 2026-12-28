package gologix_tests

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/danomagnum/gologix"
)

// TestClientReadKnown reads every tag in each test PLC, and checks some that have a fixed type.
func TestClientReadKnown(t *testing.T) {
	tcs := getTestConfig()
	for _, tc := range tcs.TagReadWriteTests {
		t.Run(tc.PlcAddress, func(t *testing.T) {
			client := gologix.NewClient(tc.PlcAddress)
			client.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
			err := client.Connect()
			if err != nil {
				t.Fatal(err)
			}
			defer client.Disconnect()
			err = client.ListAllTags(0)
			if err != nil {
				t.Fatal(err)
			}
			read, refused := 0, 0
			for _, tag := range client.KnownTags {
				m, err := client.ReadKnown(tag)
				if err != nil {
					var status gologix.CIPStatusError
					if errors.As(err, &status) || strings.Contains(err.Error(), "partial transfer") {
						refused++ // some builtin types can't be read as a whole, or it's too big
						continue
					}
					t.Errorf("%s: %v", tag.Name, err)
					continue
				}
				if len(m) == 0 {
					t.Errorf("%s: no values", tag.Name)
				}
				read++
			}
			t.Logf("read %d tags, %d could not be read", read, refused)
			if read == 0 {
				t.Error("didn't read anything")
			}

			const prefix = "program:gologix_tests."
			for name, want := range map[string]any{
				"ReadDint": int32(0), "ReadDints": []int32{}, "ReadReals": []float32{}, "ReadBool": false,
				"BoolArray64": []bool{}, "ReadString": "", "ReadStrings": []string{}, "ReadUDTs": []map[string]any{},
			} {
				tag := client.KnownTags[strings.ToLower(prefix+name)]
				m, err := client.ReadKnown(tag)
				if err != nil && strings.Contains(err.Error(), "partial transfer") {
					t.Logf("%s doesn't fit in one packet", name) // on older controllers
					continue
				}
				if err != nil {
					t.Errorf("%s: %v", name, err)
					continue
				}
				if got := m[tag.Name]; reflect.TypeOf(got) != reflect.TypeOf(want) {
					t.Errorf("%s is a %T, want %T", name, got, want)
				}
			}
		})
	}
}

// TestKnownTagToMap reads every UDT tag in each test PLC as raw data, and checks what ToMap makes of it
// against reading the members one by one.
func TestKnownTagToMap(t *testing.T) {
	tcs := getTestConfig()
	for _, tc := range tcs.TagReadWriteTests {
		t.Run(tc.PlcAddress, func(t *testing.T) {
			client := gologix.NewClient(tc.PlcAddress)
			client.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
			err := client.Connect()
			if err != nil {
				t.Fatal(err)
			}
			defer client.Disconnect()
			err = client.ListAllTags(0)
			if err != nil {
				t.Fatal(err)
			}

			tags, members := 0, 0
			seen := make(map[string]int)
			for _, tag := range client.KnownTags {
				if tag.Info.Template_ID() == 0 {
					continue
				}
				if tag.UDT == nil {
					t.Errorf("%s: no type description", tag.Name)
					continue
				}
				// a few of each type is plenty.
				if seen[tag.UDT.Name]++; seen[tag.UDT.Name] > 3 {
					continue
				}
				name := tag.Name
				if len(tag.Array_Order) > 0 {
					name += "[0]"
					tag.Array_Order = nil
				}
				read := func() (map[string]any, error) {
					v, err := client.ReadSingle(name, gologix.CIPTypeUnknown, 1)
					if err != nil {
						return nil, err
					}
					return tag.ToMap(v.([]byte))
				}
				before, err := read()
				if err != nil {
					t.Logf("skipping %s (%s): %v", name, tag.UDT.Name, err)
					continue
				}
				tags++
				values := make(map[string]any)
				readMembers(client, name, before, values)
				after, err := read()
				if err != nil {
					t.Errorf("%s: %v", name, err)
					continue
				}
				members += compareMembers(t, name, before, after, values)
			}
			t.Logf("checked %d members of %d tags", members, tags)
		})
	}
}

// readMembers reads every atomic member in m on its own.
func readMembers(client *gologix.Client, name string, m map[string]any, values map[string]any) {
	for k, v := range m {
		path := name + "." + k
		if sub, ok := v.(map[string]any); ok {
			readMembers(client, path, sub, values)
			continue
		}
		if subs, ok := v.([]map[string]any); ok {
			readMembers(client, fmt.Sprintf("%s[%d]", path, len(subs)-1), subs[len(subs)-1], values)
			continue
		}
		rv := reflect.ValueOf(v)
		if rv.Kind() == reflect.Slice {
			if rv.Type().Elem().Kind() == reflect.Bool || rv.Len() == 0 {
				continue
			}
			path = fmt.Sprintf("%s[%d]", path, rv.Len()-1)
			rv = rv.Index(rv.Len() - 1)
		}
		p := reflect.New(rv.Type())
		if err := client.Read(path, p.Interface()); err == nil {
			values[path] = p.Elem().Interface()
		}
	}
}

// compareMembers checks the values against the maps from before and after they were read.  Values that
// changed in between can't be compared.
func compareMembers(t *testing.T, name string, before, after map[string]any, values map[string]any) int {
	n := 0
	for k, b := range before {
		path, a := name+"."+k, after[k]
		if sub, ok := b.(map[string]any); ok {
			n += compareMembers(t, path, sub, a.(map[string]any), values)
			continue
		}
		if subs, ok := b.([]map[string]any); ok {
			i := len(subs) - 1
			n += compareMembers(t, fmt.Sprintf("%s[%d]", path, i), subs[i], a.([]map[string]any)[i], values)
			continue
		}
		if rv := reflect.ValueOf(b); rv.Kind() == reflect.Slice && rv.Len() > 0 {
			i := rv.Len() - 1
			path, b, a = fmt.Sprintf("%s[%d]", path, i), rv.Index(i).Interface(), reflect.ValueOf(a).Index(i).Interface()
		}
		v, ok := values[path]
		if !ok || fmt.Sprint(a) != fmt.Sprint(b) {
			continue
		}
		n++
		if fmt.Sprint(v) != fmt.Sprint(b) { // as text so NaN is equal to NaN
			t.Errorf("%s: ToMap has %v (%T), reading it gives %v", path, b, b, v)
		}
	}
	return n
}
