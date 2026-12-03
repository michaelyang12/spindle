// Package schematest validates documents against the embedded schemas. It
// is for tests only, so the validator is not linked into the binary.
package schematest

import (
	"bytes"
	"fmt"
	"sync"

	"github.com/michaelyang12/spindle/schemas"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

var (
	once     sync.Once
	compiled map[string]*jsonschema.Schema
	errInit  error
)

func load() {
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.AssertFormat()
	for _, s := range schemas.All() {
		data, _, err := schemas.Read(s.URN)
		if err != nil {
			errInit = err
			return
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			errInit = fmt.Errorf("%s: %w", s.Path, err)
			return
		}
		if err := c.AddResource(s.URN, doc); err != nil {
			errInit = fmt.Errorf("%s: %w", s.Path, err)
			return
		}
	}
	compiled = map[string]*jsonschema.Schema{}
	for _, s := range schemas.All() {
		sch, err := c.Compile(s.URN)
		if err != nil {
			errInit = fmt.Errorf("%s: %w", s.Path, err)
			return
		}
		compiled[s.URN] = sch
	}
}

// Compile compiles every embedded schema, reporting the first failure.
func Compile() error {
	once.Do(load)
	return errInit
}

// Validate checks one JSON document against the schema named by nameOrURN.
func Validate(nameOrURN string, doc []byte) error {
	if err := Compile(); err != nil {
		return err
	}
	info, ok := schemas.Lookup(nameOrURN)
	if !ok {
		return fmt.Errorf("no schema named %q", nameOrURN)
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(doc))
	if err != nil {
		return fmt.Errorf("not JSON: %w", err)
	}
	if err := compiled[info.URN].Validate(v); err != nil {
		// %#v lists every failing keyword with its location, not just the
		// top-level summary.
		return fmt.Errorf("%#v", err)
	}
	return nil
}
