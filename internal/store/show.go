package store

// List is the JSON shape of every list that can be cut short: the items
// shown, how many exist, and a hint when some were left out.
type List[T any] struct {
	Items []T    `json:"items"`
	Total int    `json:"total"`
	Shown int    `json:"shown"`
	Hint  string `json:"hint,omitempty"`
}

// NewList wraps items; hint is kept only when total exceeds what is shown.
func NewList[T any](items []T, total int, hint string) List[T] {
	if items == nil {
		items = []T{}
	}
	l := List[T]{Items: items, Total: total, Shown: len(items)}
	if total > len(items) {
		l.Hint = hint
	}
	return l
}

type Ref struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
