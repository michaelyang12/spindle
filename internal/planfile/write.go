package planfile

import "encoding/json"

// SchemaURN is the plan format's schema, written as $schema.
const SchemaURN = "urn:spindle:plan:1"

// document is a plan file as written: keys in a readable order, every
// why kept.
type document struct {
	Schema      string  `json:"$schema"`
	Version     int     `json:"version"`
	Description *string `json:"description,omitempty"`
	Undoes      *Undoes `json:"undoes,omitempty"`
	Ops         []docOp `json:"ops"`
}

type docOp struct {
	Op              string   `json:"op"`
	Why             *string  `json:"why,omitempty"`
	Playlist        string   `json:"playlist,omitempty"`
	Playlists       []string `json:"playlists,omitempty"`
	Name            string   `json:"name,omitempty"`
	Description     *string  `json:"description,omitempty"`
	Public          *bool    `json:"public,omitempty"`
	Tracks          []any    `json:"tracks,omitzero"`
	Position        *int     `json:"position,omitempty"`
	AllowDuplicates bool     `json:"allow_duplicates,omitempty"`
	AllCopies       bool     `json:"all_copies,omitempty"`
}

type docTrack struct {
	URI string  `json:"uri"`
	Why *string `json:"why"`
}

// MarshalJSON writes the plan as a format 1 document with its rationale,
// which Parse reads back to the same plan.
func (p *Plan) MarshalJSON() ([]byte, error) {
	d := document{Schema: SchemaURN, Version: Version, Description: p.Description, Undoes: p.Undoes, Ops: make([]docOp, len(p.Ops))}
	for i, o := range p.Ops {
		d.Ops[i] = docOp{Op: o.Op, Why: o.Why, Playlist: o.Playlist, Playlists: o.Playlists, Name: o.Name, Description: o.Description,
			Public: o.Public, Position: o.Position, AllowDuplicates: o.AllowDuplicates, AllCopies: o.AllCopies}
		if o.Tracks != nil {
			ts := make([]any, len(o.Tracks))
			for j, t := range o.Tracks {
				ts[j] = t
				if j < len(o.TrackWhy) && o.TrackWhy[j] != nil {
					ts[j] = docTrack{URI: t, Why: o.TrackWhy[j]}
				}
			}
			d.Ops[i].Tracks = ts
		}
	}
	return json.Marshal(d)
}
