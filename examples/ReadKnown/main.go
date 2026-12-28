package main

import (
	"fmt"
	"log"
	"maps"
	"slices"

	"github.com/danomagnum/gologix"
)

// Demo program for reading tags when you don't have go types that match them.
//
// ReadKnown decodes a tag with the type description from the controller, so a UDT comes back as a
// map[string]any with its member names as the keys. If you know the type ahead of time, reading into
// a struct is less work to use. See the SimpleRead and UDTReadWrite examples for that.
func main() {
	// setup the client.  If you need a different path you'll have to set that.
	client := gologix.NewClient("192.168.2.241")
	err := client.Connect()
	if err != nil {
		log.Printf("Error opening client. %v", err)
		return
	}
	defer client.Disconnect()

	// ReadKnown needs the type descriptions, which come with the tag list. You only have to do this
	// once, unless a new program is downloaded to the controller.
	err = client.ListAllTags(0)
	if err != nil {
		log.Printf("Error getting tag list. %v", err)
		return
	}

	// KnownTags uses lower case names for its keys. Tags in a program start with "program:name."
	tag, ok := client.KnownTags["program:gologix_tests.readudt"]
	if !ok {
		log.Printf("ReadUDT isn't in the controller")
		return
	}
	udt, err := client.ReadKnown(tag)
	if err != nil {
		log.Printf("Error reading %s. %v", tag.Name, err)
		return
	}

	// The members have the same go types you'd use to read them on their own: int32 for a DINT, float32
	// for a REAL and so on. The names are case sensitive here.
	field1, ok := udt["Field1"].(int32)
	if !ok {
		log.Printf("Field1 is a %T, not an int32", udt["Field1"])
		return
	}
	log.Printf("%s.Field1 = %d", tag.Name, field1)

	// A tag that isn't a single UDT has no member names, so its value is under the tag's name.
	// Arrays are slices: this one is a []int32.
	tag, ok = client.KnownTags["program:gologix_tests.readdints"]
	if !ok {
		log.Printf("ReadDints isn't in the controller")
		return
	}
	dints, err := client.ReadKnown(tag)
	if err != nil {
		log.Printf("Error reading %s. %v", tag.Name, err)
		return
	}
	log.Printf("%s = %v", tag.Name, dints[tag.Name])

	// This works for any type, so you can go through all of the controller scoped UDTs.
	for _, name := range slices.Sorted(maps.Keys(client.KnownTags)) {
		tag := client.KnownTags[name]
		if tag.UDT == nil || tag.Parent != nil {
			continue
		}
		value, err := client.ReadKnown(tag)
		if err != nil {
			// The controller doesn't allow reading some builtin types, like MESSAGE, as a whole. A UDT
			// that doesn't fit in one packet can't be read this way either.
			fmt.Printf("%s (%s): %v\n", tag.Name, tag.UDT.Name, err)
			continue
		}
		fmt.Printf("%s (%s)\n", tag.Name, tag.UDT.Name)
		show("  ", value)
	}
}

// show prints every value in a map. UDTs inside of a UDT are maps too, and arrays of UDTs are slices
// of maps.
func show(indent string, m map[string]any) {
	for _, name := range slices.Sorted(maps.Keys(m)) {
		switch v := m[name].(type) {
		case map[string]any:
			fmt.Printf("%s%s\n", indent, name)
			show(indent+"  ", v)
		case []map[string]any:
			for i := range v {
				fmt.Printf("%s%s[%d]\n", indent, name, i)
				show(indent+"  ", v[i])
			}
		default:
			fmt.Printf("%s%s = %v\n", indent, name, v)
		}
	}
}
