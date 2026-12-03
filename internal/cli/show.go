package cli

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/store"
)

func (a *app) showCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show <subject> | show <type> <ref>",
		Short: "Show one track, artist, album or playlist from the local library",
		Long: `<ref> can be a Spotify ID, URI or open.spotify.com URL, or a name.
Tracks and albums also accept "artist - title". A subject as used by
spindle tag and spindle note (track:<ref>, a Spotify URI or URL) can stand
alone: spindle show track:2V5VQK8qLPMZ3eyz5JQHBZ. Ambiguous names list the
candidates.`,
		Example: `  spindle show track "Bonobo - Kerala"
  spindle show artist:Khruangbin
  spindle show spotify:playlist:6aWdjOr3Bf3yLeNhHnXmV1 --limit 0`,
		// Flags are parsed by the subcommand the subject picks.
		DisableFlagParsing: true,
		RunE: func(c *cobra.Command, args []string) error {
			typ, ref, help, first := "", "", false, ""
			for _, arg := range args {
				switch {
				case arg == "-h" || arg == "--help":
					help = true
				case strings.HasPrefix(arg, "-"):
				case first == "":
					first = arg
					typ, ref = subjectType(arg)
				}
			}
			if typ == "" {
				if help || first == "" {
					return c.Help()
				}
				return usageError(c, fmt.Errorf("unknown command %q for %q: give a type (spindle show track <ref>) or a subject (track:<ref>, a Spotify URI or URL)", first, c.CommandPath()))
			}
			sub, _, err := c.Find([]string{typ})
			if err != nil || sub == c {
				return usageError(c, fmt.Errorf("spindle cannot show %s %s", article(typ), typ))
			}
			if help {
				return sub.Help()
			}
			if ref == "" {
				return &subcommandError{sub.CommandPath(), usageError(sub, fmt.Errorf("%q names no %s", first, typ))}
			}
			if err := sub.ParseFlags(args); err != nil {
				return &subcommandError{sub.CommandPath(), usageError(sub, err)}
			}
			pos := sub.Flags().Args()
			if err := sub.ValidateArgs(pos); err != nil {
				return &subcommandError{sub.CommandPath(), err}
			}
			sub.SetContext(c.Context())
			if err := sub.RunE(sub, pos); err != nil {
				return &subcommandError{sub.CommandPath(), err}
			}
			return nil
		},
	}
	cmd.AddCommand(a.showTrackCmd(), a.showArtistCmd(), a.showAlbumCmd(), a.showPlaylistCmd())
	return cmd
}

// subjectType is the type a subject argument names (track:<ref>, a Spotify
// URI or URL) and the reference in it, or "" for anything else.
func subjectType(arg string) (typ, ref string) {
	if t, r, ok := strings.Cut(arg, ":"); ok && slices.Contains(store.SubjectTypes, t) {
		return t, strings.TrimSpace(r)
	}
	if kind, _, ok := spotifyRef(arg); ok {
		return kind, arg
	}
	return "", ""
}

func article(word string) string {
	if word != "" && strings.ContainsRune("aeiou", rune(word[0])) {
		return "an"
	}
	return "a"
}

// subcommandError is an error of a subcommand one command ran itself (show
// <subject>), so fixes name the subcommand.
type subcommandError struct {
	path string
	err  error
}

func (e *subcommandError) Error() string { return e.err.Error() }
func (e *subcommandError) Unwrap() error { return e.err }

// stripType drops a "<typ>:" subject prefix from ref.
func stripType(typ, ref string) string {
	if rest, ok := strings.CutPrefix(ref, typ+":"); ok {
		return strings.TrimSpace(rest)
	}
	return ref
}
