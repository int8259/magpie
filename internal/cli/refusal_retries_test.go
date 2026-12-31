package cli

import (
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

func TestScopedRefusalGroupCLI(t *testing.T) {
	var g provider.Group
	checkRefusalSetting(t, func(pair string) error { return applyGroupPairs(&g, []string{pair}, nil, false) }, &g.RefusalRetries)
}

func checkRefusalSetting(t *testing.T, set func(string) error, field **int) {
	t.Helper()
	for _, tc := range []struct {
		value string
		want  int
		bad   bool
	}{
		{"3", 3, false}, {"0", 0, false}, {"-1", 0, true}, {"", 0, true}, {"1.5", 0, true}, {"default", -1, false},
	} {
		err := set("refusalRetries=" + tc.value)
		if (err != nil) != tc.bad || (*field == nil) != (tc.want < 0) || *field != nil && **field != tc.want {
			t.Fatalf("value %q: got %v, error %v, want %d", tc.value, *field, err, tc.want)
		}
	}
}

func TestScopedRefusalProviderCLI(t *testing.T) {
	var p provider.Provider
	checkRefusalSetting(t, func(pair string) error { return applyPairs(&p, []string{pair}) }, &p.RefusalRetries)
}
