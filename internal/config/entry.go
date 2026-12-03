package config

import (
	"os"
	"strconv"
)

// Entry is one setting as spindle config reports it (common.v2.json
// ConfigKey): its effective value, where that comes from, and the value
// saved in config.json. Secret values are never filled in.
type Entry struct {
	Key         string  `json:"key"`
	Type        string  `json:"type"`
	Description string  `json:"description"`
	Env         string  `json:"env"`
	Value       any     `json:"value"`
	Source      *string `json:"source"`
	FileValue   any     `json:"file_value"`
	Default     any     `json:"default"`
	Secret      bool    `json:"secret"`
	Redacted    bool    `json:"redacted"`
}

// Sources of an entry's value.
const (
	SourceEnv     = "env"
	SourceFile    = "file"
	SourceDefault = "default"
)

// Describe reports key k given the saved config file: the environment
// variable when set, else config.json, else the default. A bad environment
// value is an *InvalidError, as Load reports it.
func Describe(k Key, file Config) (Entry, error) {
	e := Entry{Key: k.Name, Type: k.Type, Description: k.Help, Env: k.Env, Default: k.Default, Secret: k.Secret}
	fv, err := file.Get(k.Name)
	if err != nil {
		return Entry{}, err
	}
	e.FileValue = typed(k, fv)
	src := ""
	if v, ok := os.LookupEnv(k.Env); ok && v != "" {
		var probe Config
		if err := probe.Set(k.Name, v); err != nil {
			return Entry{}, &InvalidError{Source: "env", Name: k.Env, Value: v, Err: err}
		}
		ev, _ := probe.Get(k.Name)
		e.Value, src = typed(k, ev), SourceEnv
	}
	switch {
	case src != "":
	case e.FileValue != nil:
		e.Value, src = e.FileValue, SourceFile
	case k.Default != nil:
		e.Value, src = k.Default, SourceDefault
	}
	if src != "" {
		e.Source = &src
	}
	if k.Secret {
		e.Redacted = e.Value != nil || e.FileValue != nil
		e.Value, e.FileValue = nil, nil
	}
	return e, nil
}

// Entries describes every key, in Keys order.
func Entries(file Config) ([]Entry, error) {
	out := make([]Entry, 0, len(Keys))
	for _, k := range Keys {
		e, err := Describe(k, file)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

// FileValue is the value key k has in the saved config, typed for JSON;
// nil when it has none or the key is secret.
func FileValue(k Key, file Config) any {
	if k.Secret {
		return nil
	}
	v, err := file.Get(k.Name)
	if err != nil {
		return nil
	}
	return typed(k, v)
}

// typed converts a value as Config.Get returns it to the key's JSON type;
// "" is nil.
func typed(k Key, v string) any {
	if v == "" {
		return nil
	}
	if k.Type == "integer" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return v
}
