package contract

// Judgment causes (urn:spindle:common:2#/$defs/JudgmentCause).
const (
	CauseRequested      = "requested"
	CauseEnergyReplaced = "energy_replaced"
	CauseVocabRenamed   = "vocab_renamed"
	CauseVocabMerged    = "vocab_merged"
	CauseVocabRetired   = "vocab_retired"
)

// TagRef is a vocabulary tag and its kind.
type TagRef struct {
	Tag  string `json:"tag"`
	Kind string `json:"kind"`
}

// JudgmentRecord is one judgment row as written.
type JudgmentRecord struct {
	ID       int64   `json:"id"`
	Op       string  `json:"op"`
	Tag      *string `json:"tag"`
	Cause    string  `json:"cause"`
	CauseRef *string `json:"cause_ref"`
}

// NoteEntry is a recorded note.
type NoteEntry struct {
	JudgmentID int64  `json:"judgment_id"`
	Text       string `json:"text"`
	CreatedAt  string `json:"created_at"`
}
