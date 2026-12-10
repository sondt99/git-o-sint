package main

import (
	"encoding/json"
	"flag"
	"strconv"

	"github.com/sondt99/git-o-sint/internal/model"
)

// parsePositional parses args allowing flags to appear after positional
// arguments. Go's flag package stops at the first non flag token, which makes
// the natural invocation "gosint scan torvalds --format json" silently ignore
// every flag. Looping the parser fixes that without a third party dependency.
func parsePositional(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return positional, nil
		}
		positional = append(positional, rest[0])
		args = rest[1:]
	}
}

func parseInt64(s string) (int64, error) { return strconv.ParseInt(s, 10, 64) }

func unmarshalReport(blob []byte, r *model.Report) error { return json.Unmarshal(blob, r) }
