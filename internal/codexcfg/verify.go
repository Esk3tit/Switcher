package codexcfg

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// verifyEdit is the last check before an edit is saved. It knows nothing of
// how the edit was made: it compares the two files, as settings and as text.
// port is the listener Switcher's entry must name afterwards, 0 for none;
// original is the user's provider line an undo puts back.
func verifyEdit(before, after []byte, original string, port int) error {
	if err := checkSize(after); err != nil {
		return err
	}
	was, wasProvider, _, err := splitSettings(before)
	if err != nil {
		return err
	}
	is, isProvider, isEntry, err := splitSettings(after)
	if err != nil {
		return err
	}
	oldLayout, err := parseLayout(before)
	if err != nil {
		return err
	}
	newLayout, err := parseLayout(after)
	if err != nil {
		return err
	}

	line := string(before[oldLayout.selection.start:oldLayout.selection.end])
	newLine := string(after[newLayout.selection.start:newLayout.selection.end])
	provider, asWritten := wasProvider, isEntry == nil
	switch {
	case port != 0:
		// Undo later looks for exactly these bytes, so the same settings
		// written any other way would be refused then.
		newline, ok := strings.CutPrefix(newLine, providerLine)
		generated := []byte(generatedBlock(port, newline))
		under, exact := bytes.CutPrefix(after[newLayout.block.start:newLayout.block.end], generated)
		// Nor may the entry hold more, under a header anywhere in the file.
		_, _, whole, err := splitSettings(generated)
		line, provider = providerLine, providerID
		asWritten = ok && (newline == "\n" || newline == "\r\n") && exact && onlyComments(under) && err == nil && sameValue(whole, isEntry)
	case oldLayout.selected == providerID:
		line, provider = original, providerIn(original)
	}
	if !asWritten || !sameValue(provider, isProvider) {
		return fmt.Errorf("%w: the edit would not leave the expected provider", ErrConfigConflict)
	}
	if !sameValue(was, is) || !slices.Equal(userLines(before, oldLayout, line),
		userLines(after, newLayout, newLine)) {
		return fmt.Errorf("%w: the edit would change more than Switcher's own lines", ErrConfigConflict)
	}
	return nil
}

// splitSettings parses raw and takes out the two settings Switcher owns.
func splitSettings(raw []byte) (rest map[string]any, provider, entry any, err error) {
	rest = map[string]any{}
	if err := toml.Unmarshal(raw, &rest); err != nil {
		return nil, nil, nil, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}
	provider = rest["model_provider"]
	delete(rest, "model_provider")
	if providers, ok := rest["model_providers"].(map[string]any); ok {
		entry = providers[providerID]
		delete(providers, providerID)
		// An empty table the user wrote is a line of its own: userLines.
		if len(providers) == 0 {
			delete(rest, "model_providers")
		}
	}
	return rest, provider, entry, nil
}

// userLines are the lines outside Switcher's entry, in order and without
// blank ones, with selection standing for the provider line. A file without
// a provider line has it at the top, where setup puts it.
func userLines(raw []byte, layout tomlLayout, selection string) []string {
	var lines []string
	add := func(line string) {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, strings.TrimRight(line, "\r\n"))
		}
	}
	if !layout.selection.valid() {
		add(selection)
	}
	at := 0
	for line := range bytes.Lines(raw) {
		start := at
		at += len(line)
		inEntry := layout.block.valid() && start >= layout.block.start && start < layout.block.end
		switch {
		case layout.selection.valid() && start == layout.selection.start:
			add(selection)
		case !inEntry || onlyComments(line):
			add(string(line))
		}
	}
	return lines
}

// sameValue is reflect.DeepEqual for parsed TOML, except that nan is nan.
func sameValue(a, b any) bool {
	switch a := a.(type) {
	case map[string]any:
		b, ok := b.(map[string]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for key, value := range a {
			other, present := b[key]
			if !present || !sameValue(value, other) {
				return false
			}
		}
		return true
	case []any:
		b, ok := b.([]any)
		return ok && slices.EqualFunc(a, b, sameValue)
	case float64:
		b, ok := b.(float64)
		return ok && (a == b || a != a && b != b)
	}
	return reflect.DeepEqual(a, b)
}
