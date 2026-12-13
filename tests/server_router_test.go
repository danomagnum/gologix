package gologix_tests

import (
	"testing"

	"github.com/danomagnum/gologix"
)

func TestPathRouterHandleRegistersEachRole(t *testing.T) {
	r := gologix.PathRouter{}
	tags := &gologix.MapTagProvider{}
	io := &gologix.IOProvider[struct{}, struct{}]{}
	r.Handle([]byte{1, 0}, tags)
	r.Handle([]byte{1, 1}, io)

	if p, err := r.ResolveTags([]byte{1, 0}); err != nil || p != tags {
		t.Errorf("tags at 1,0: %v %v", p, err)
	}
	if _, err := r.ResolveIO([]byte{1, 0}); err == nil {
		t.Errorf("MapTagProvider registered as an IO handler")
	}
	if h, err := r.ResolveIO([]byte{1, 1}); err != nil || h != io {
		t.Errorf("io at 1,1: %v %v", h, err)
	}
	if _, err := r.ResolveTags([]byte{1, 1}); err == nil {
		t.Errorf("IOProvider registered as a tag provider")
	}

	// separate objects can share a path
	r.HandleIO([]byte{1, 0}, io)
	if p, _ := r.ResolveTags([]byte{1, 0}); p != tags {
		t.Errorf("HandleIO replaced the tag provider")
	}

	defer func() {
		if recover() == nil {
			t.Errorf("Handle accepted a value that is neither a TagProvider nor an IOHandler")
		}
	}()
	r.Handle([]byte{1, 2}, 42)
}
