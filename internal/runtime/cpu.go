package runtime

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// A full save holds running processes, which may already use the saving
// CPU's instructions; gVisor refuses to restore one on a CPU that lacks any
// of them ("incompatible FeatureSet: missing features: map[avx:{} ...]").

var missingFeatures = regexp.MustCompile(`incompatible FeatureSet: missing features: map\[([^\]]*)\]`)

// RestoreRefusal turns gVisor's refusal of a CPU without the save's features
// into ErrUnsupported naming them and what to do; other errors pass as they
// are.
func RestoreRefusal(err error) error {
	if err == nil {
		return nil
	}
	m := missingFeatures.FindStringSubmatch(err.Error())
	if m == nil {
		return err
	}
	var names []string
	for _, f := range strings.Fields(m[1]) {
		if name, _, ok := strings.Cut(f, ":"); ok && name != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return fmt.Errorf("%w: this server's CPU lacks features the CPU that made this full save had (%s): a full save resumes only on a CPU with the same features; resume or copy it on such a server, or move with a quick save, which holds files only (docs/compatibility.md)",
		ErrUnsupported, strings.Join(names, ", "))
}
