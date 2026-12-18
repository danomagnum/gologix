package server

import (
	"github.com/danomagnum/gologix/eip"
)

// resolveTagRef returns the full tag name r refers to. Access by instance needs p to be Instanceable.
func resolveTagRef(r eip.TagRef, p TagProvider) (string, bool) {
	if !r.BySymbol {
		return r.Name, true
	}
	inst, ok := p.(Instanceable)
	if !ok {
		return "", false
	}
	base, ok := inst.TagByInstance(r.Instance)
	if !ok {
		return "", false
	}
	return base + r.Name, true
}
