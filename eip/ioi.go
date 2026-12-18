package eip

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

type tagPartDescriptor struct {
	FullPath    string
	BasePath    string
	Array_Order []int
	BitNumber   int
	BitAccess   bool
}

var bit_access_regex, _ = regexp.Compile(`\.\d+$`)
var array_access_regex, _ = regexp.Compile(`\[([\d]|[,]|[\s])*\]$`)

func (tag *tagPartDescriptor) Parse(tagpath string) error {
	var err error
	tag.FullPath = tagpath
	tag.BasePath = tagpath

	// Check if tag is accessing a bit in the data
	bitpos := bit_access_regex.FindStringIndex(tagpath)
	if bitpos == nil {
		tag.BitAccess = false
	} else {
		tag.BitAccess = true
		bit_access_text := tagpath[bitpos[0]+1 : bitpos[1]]
		tag.BasePath = strings.ReplaceAll(tag.BasePath, bit_access_text, "")
		tag.BitNumber, err = strconv.Atoi(bit_access_text)
		if err != nil {
			return fmt.Errorf("could't parse %v to a bit portion of tag. %w", bit_access_text, err)
		}
	}

	// check if tag is accessing an array
	arrpos := array_access_regex.FindStringIndex(tagpath)
	if arrpos == nil {
		tag.Array_Order = nil
	} else {
		arr_access_text := tagpath[arrpos[0]+1 : arrpos[1]-1]
		tag.BasePath = strings.ReplaceAll(tag.BasePath, arr_access_text, "")
		if strings.Contains(arr_access_text, ",") {
			parts := strings.Split(arr_access_text, ",")
			tag.Array_Order = make([]int, len(parts))
			for i, part := range parts {
				tag.Array_Order[i], err = strconv.Atoi(part)
				if err != nil {
					return fmt.Errorf("could't parse %v to an array position. %w", arr_access_text, err)
				}
			}

		} else {
			tag.Array_Order = make([]int, 1)
			tag.Array_Order[0], err = strconv.Atoi(arr_access_text)
			if err != nil {
				return fmt.Errorf("could't parse %v to an array position. %w", arr_access_text, err)
			}
		}
	}

	return nil

}

// parse the tag name into its base tag (remove array index or bit) and get the array index if it exists
func ParseTagName(tagpath string) (tag tagPartDescriptor, err error) {
	err = tag.Parse(tagpath)
	return

}

// this is the default buffer size for tag IOI generation.
const DefaultIOIBufferSize = 256

func MarshalIOIPart(tagpath string) ([]byte, error) {
	t, err := ParseTagName(tagpath)
	if err != nil {
		return nil, fmt.Errorf("could not parse tag path: %w", err)
	}
	tag_size := len(t.BasePath)
	need_extend := false
	if tag_size%2 == 1 {
		need_extend = true
		//tag_size += 1
	}

	tag_name_header := [2]byte{byte(segmentTypeExtendedSymbolic), byte(tag_size)}
	tag_name_msg := append(tag_name_header[:], []byte(t.BasePath)...)
	// has to be an even number of bytes.
	if need_extend {
		tag_name_msg = append(tag_name_msg, []byte{0x00}...)
	}
	return tag_name_msg, nil
}

// these next functions are for reversing the bytes back to a tag string
func getAsciiTagPart(item *CIPItem) (string, error) {
	var tag_len byte
	err := item.DeSerialize(&tag_len)
	if err != nil {
		return "", fmt.Errorf("problem getting tag len. %w", err)
	}
	b := make([]byte, tag_len)
	err = item.DeSerialize(&b)
	if err != nil {
		return "", fmt.Errorf("problem reading tag path. %w", err)
	}
	if tag_len%2 == 1 {
		var pad byte
		err = item.DeSerialize(&pad)
		if err != nil {
			return "", fmt.Errorf("problem reading pad byte. %w", err)
		}
	}

	tag_str := string(b)
	return tag_str, nil
}
func GetTagFromPath(item *CIPItem) (string, error) {
	return parseTagPath(item, false)
}

// TagRef is a tag path from a request. When bySymbol is set the tag is
// addressed by Symbol Object (class 0x6B) instance and name holds only the
// member/element suffix that follows it.
type TagRef struct {
	BySymbol bool
	Instance uint32
	Name     string
}

// ReadTagRef parses a tag path that starts with either a symbolic segment
// or a Symbol Object class + instance.
func ReadTagRef(item *CIPItem) (TagRef, error) {
	start := item.Pos
	var cls CIPClass
	if err := cls.Read(item); err != nil || cls != CipObject_Symbol {
		item.Pos = start
		name, err := GetTagFromPath(item)
		return TagRef{Name: name}, err
	}
	var inst CIPInstance
	if err := inst.Read(item); err != nil {
		return TagRef{}, fmt.Errorf("couldn't get symbol instance: %w", err)
	}
	suffix, err := parseTagPath(item, true)
	if err != nil {
		return TagRef{}, err
	}
	return TagRef{BySymbol: true, Instance: uint32(inst), Name: suffix}, nil
}

// parseTagPath reads symbolic, member and element segments. rooted means the
// tag itself was given by symbol instance so the result is a suffix.
func parseTagPath(item *CIPItem, rooted bool) (string, error) {

	tag_str := ""

morepath:
	for {
		// we haven't read all the tag path info
		var tag_path_type byte
		err := item.DeSerialize(&tag_path_type)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return tag_str, nil

			}
			return "", fmt.Errorf("couldn't get path part type: %w", err)
		}
		switch tag_path_type {
		case 0x28:
			// one byte index
			if len(tag_str) == 0 && !rooted {
				return "", fmt.Errorf("array index without preceding tag")
			}
			var array_index byte
			err = item.DeSerialize(&array_index)
			if err != nil {
				return "", fmt.Errorf("couldn't get array index: %w", err)
			}
			if strings.HasSuffix(tag_str, "]") {
				tag_str = fmt.Sprintf("%s,%d]", tag_str[:len(tag_str)-1], array_index)
			} else {
				tag_str = fmt.Sprintf("%s[%d]", tag_str, array_index)
			}
		case 0x29:
			// two byte index
			if len(tag_str) == 0 && !rooted {
				return "", fmt.Errorf("array index without preceding tag")
			}
			var pad byte
			err = item.DeSerialize(&pad)
			if err != nil {
				return "", fmt.Errorf("couldn't get padding: %w", err)
			}
			var array_index uint16
			err = item.DeSerialize(&array_index)
			if err != nil {
				return "", fmt.Errorf("couldn't get array index: %w", err)
			}
			if strings.HasSuffix(tag_str, "]") {
				tag_str = fmt.Sprintf("%s,%d]", tag_str[:len(tag_str)-1], array_index)
			} else {
				tag_str = fmt.Sprintf("%s[%d]", tag_str, array_index)
			}
		case 0x91:
			// ascii portion of tag path
			s, err := getAsciiTagPart(item)
			if err != nil {
				return "", fmt.Errorf("problem in ascii tag part: %w", err)
			}
			if tag_str == "" && !rooted {
				tag_str = s
			} else {
				tag_str = fmt.Sprintf("%s.%s", tag_str, s)
			}
		default:
			// this byte does not indicate the tag path is continuing.  go back by one in the item's data buffer to "unread" it.
			item.Pos--
			break morepath
		}

	}

	return tag_str, nil

}
