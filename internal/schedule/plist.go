package schedule

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// ReadJob reads back the Job a plist written by Plist describes, so it can
// be installed again under another label.
func ReadJob(path string) (Job, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Job{}, err
	}
	j, err := parsePlist(data)
	if err != nil {
		return Job{}, fmt.Errorf("reading %s: %w", path, err)
	}
	return j, nil
}

// parsePlist reads the top-level dict of a property list: the keys Plist
// writes, others skipped.
func parsePlist(data []byte) (Job, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var j Job
	var key string
	depth := 0 // inside <plist><dict>
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return j, err
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			if end, ok := tok.(xml.EndElement); ok && end.Name.Local == "dict" && depth == 2 {
				depth--
			}
			continue
		}
		switch {
		case depth < 2 && (start.Name.Local == "plist" || start.Name.Local == "dict"):
			depth++
			continue
		case depth < 2:
			continue
		}
		switch start.Name.Local {
		case "key":
			if err := dec.DecodeElement(&key, &start); err != nil {
				return j, err
			}
		case "string":
			var s string
			if err := dec.DecodeElement(&s, &start); err != nil {
				return j, err
			}
			switch key {
			case "Label":
				j.Label = s
			case "StandardOutPath":
				j.LogPath = s
			}
		case "integer":
			var s string
			if err := dec.DecodeElement(&s, &start); err != nil {
				return j, err
			}
			if key == "StartInterval" {
				n, err := strconv.Atoi(strings.TrimSpace(s))
				if err != nil {
					return j, fmt.Errorf("StartInterval: %w", err)
				}
				j.Interval = time.Duration(n) * time.Second
			}
		case "array":
			var arr struct {
				Strings []string `xml:"string"`
			}
			if err := dec.DecodeElement(&arr, &start); err != nil {
				return j, err
			}
			if key == "ProgramArguments" && len(arr.Strings) > 0 {
				j.Program, j.Args = arr.Strings[0], arr.Strings[1:]
			}
		case "dict":
			var d struct {
				Inner []byte `xml:",innerxml"`
			}
			if err := dec.DecodeElement(&d, &start); err != nil {
				return j, err
			}
			if key == "EnvironmentVariables" {
				env, err := parseStringDict(d.Inner)
				if err != nil {
					return j, err
				}
				j.Env = env
			}
		default:
			if err := dec.Skip(); err != nil {
				return j, err
			}
		}
	}
	if j.Program == "" {
		return j, errors.New("no ProgramArguments")
	}
	return j, nil
}

// parseStringDict reads <key>k</key><string>v</string> pairs.
func parseStringDict(inner []byte) (map[string]string, error) {
	dec := xml.NewDecoder(bytes.NewReader(inner))
	out := map[string]string{}
	var key string
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		var s string
		if err := dec.DecodeElement(&s, &start); err != nil {
			return nil, err
		}
		if start.Name.Local == "key" {
			key = s
		} else if key != "" {
			out[key] = s
		}
	}
}
