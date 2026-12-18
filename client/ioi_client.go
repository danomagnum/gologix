package client

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"

	"github.com/danomagnum/gologix/eip"
)

// Internal Object Identifier. Used to specify a tag name in the controller
// the Buffer has the CIP route for a tag path.
type tagIOI struct {
	Path        string
	Type        eip.CIPType
	BitAccess   bool
	BitPosition int
	Buffer      []byte
}

func (ioi *tagIOI) Write(p []byte) (n int, err error) {
	ioi.Buffer = append(ioi.Buffer, p...)
	return len(p), nil
}

func (ioi *tagIOI) Bytes() []byte {
	return ioi.Buffer
}

func (ioi *tagIOI) Len() int {
	return len(ioi.Buffer)
}

// The IOI is the tag name structure that CIP requires.  It's parsed out into tag length, tag name pairs with additional
// data on the backside to indicate what index is requested if needed.
func (client *Client) newIOI(tagpath string, datatype eip.CIPType) (ioi *tagIOI, err error) {
	client.ioi_cache_lock.Lock()
	defer client.ioi_cache_lock.Unlock()

	if client.ioi_cache == nil {
		client.ioi_cache = make(map[string]*tagIOI)
	}
	ioi = new(tagIOI)
	// CIP doesn't care about case.  But we'll make it lowercase to match
	// the encodings shown in 1756-PM020H-EN-P
	tagpath = strings.ToLower(tagpath)

	// on firmwares greater than 20, we can do some optimizations.
	if client.firmware() > 20 {
		tag_info, ok := client.KnownTags[tagpath]
		if ok {
			// we'll assume the user knows what they're doing if they're dumping data into a struct.
			/*
				if tag_info.Info.Type != datatype && (datatype != CIPTypeUnknown && datatype != CIPTypeStruct) {
					err = fmt.Errorf("data type mismatch for IOI. %v was specified, but I have reason to believe that it's really %v", datatype, tag_info.Info.Type)
					return
				}
			*/
			if tag_info.Info.Type != 0 && datatype != eip.CIPTypeStruct && datatype != eip.CIPTypeUnknown && datatype != eip.CIPTypeSTRING {
				ioi.Buffer = tag_info.Bytes()
				return
			}
		}
	}

	extant, exists := client.ioi_cache[tagpath]
	if exists {
		ioi = extant
		return
	}
	tag_array := strings.Split(tagpath, ".")

	ioi.Path = tagpath
	ioi.Type = datatype
	// we'll build this byte structure up as we go.
	ioi.Buffer = make([]byte, 0, eip.DefaultIOIBufferSize)

	for _, tag_part := range tag_array {
		if strings.HasSuffix(tag_part, "]") {
			// part of an array
			start_index := strings.Index(tag_part, "[")
			ioi_part, err := eip.MarshalIOIPart(tag_part[0:start_index])
			if err != nil {
				return nil, err
			}
			_, err = ioi.Write(ioi_part)
			if err != nil {
				return ioi, fmt.Errorf("problem writing ioi part %w", err)

			}

			t, err := eip.ParseTagName(tag_part)
			if err != nil {
				return nil, fmt.Errorf("problem parsing path: %w", err)
			}

			for _, order_size := range t.Array_Order {
				if order_size < 256 {
					// byte, byte
					index_part := []byte{byte(eip.CIPElement_8bit), byte(order_size)}
					err = binary.Write(ioi, binary.LittleEndian, index_part)
					if err != nil {
						return nil, fmt.Errorf("problem reading index part. %w", err)
					}
				} else if order_size < 65536 {
					// uint16, uint16
					index_part := []uint16{uint16(eip.CIPElement_16bit), uint16(order_size)}
					err = binary.Write(ioi, binary.LittleEndian, index_part)
					if err != nil {
						return nil, fmt.Errorf("problem reading index part. %w", err)
					}
				} else {
					// uint16, uint32
					index_part0 := []uint16{uint16(eip.CIPElement_32bit)}
					err = binary.Write(ioi, binary.LittleEndian, index_part0)
					if err != nil {
						return nil, err
					}
					index_part1 := []uint32{uint32(order_size)}
					err = binary.Write(ioi, binary.LittleEndian, index_part1)
					if err != nil {
						return nil, err
					}
				}
			}

		} else {
			// not part of an array
			bit_access, err := strconv.Atoi(tag_part)
			if err == nil && bit_access <= 31 {
				// This is a bit access.
				// we won't do anything for now and will just parse the
				// bit out of the word when that time comes.
				ioi.BitAccess = true
				ioi.BitPosition = bit_access
				continue
			}
			ioi_part, err := eip.MarshalIOIPart(tag_part)
			if err != nil {
				return nil, err
			}
			_, err = ioi.Write(ioi_part)
			if err != nil {
				return nil, err
			}

		}

	}

	client.ioi_cache[tagpath] = ioi
	return
}
