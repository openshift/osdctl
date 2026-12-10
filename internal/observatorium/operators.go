package observatorium

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// VersionInstall is the successful-install count for one operator version.
type VersionInstall struct {
	Version string  `json:"version"`
	Count   float64 `json:"count"`
}

// OperatorStatus aggregates the sre:operators recording rules for one operator.
// All counts refer to installs during the last 7 days (the same window the SRE
// Operators Grafana dashboard uses), not current fleet state.
type OperatorStatus struct {
	Name       string           `json:"name"`
	Installs7d float64          `json:"installs_7d"`
	Versions   []VersionInstall `json:"versions"`
	Failed     float64          `json:"failed"`
	Missing    float64          `json:"missing"`
}

// Dominant returns the version with the highest successful-install count.
func (s *OperatorStatus) Dominant() *VersionInstall {
	if len(s.Versions) == 0 {
		return nil
	}
	dominant := &s.Versions[0]
	for i := range s.Versions[1:] {
		if s.Versions[i+1].Count > dominant.Count {
			dominant = &s.Versions[i+1]
		}
	}
	return dominant
}

// DominantPercent is the dominant version's share of installs in the window.
func (s *OperatorStatus) DominantPercent() float64 {
	if s.Installs7d == 0 {
		return 0
	}
	if d := s.Dominant(); d != nil {
		return 100 * d.Count / s.Installs7d
	}
	return 0
}

// versionShaRegexp matches the short commit SHA suffix in versions produced by
// git describe (e.g. the "4799ce1" in "0.1.1008-g4799ce1").
var versionShaRegexp = regexp.MustCompile(`-g([0-9a-f]{7,40})$`)

// shaRegexp is the allow-list for user-supplied commit SHAs: 7-40 lowercase
// hexadecimal characters (short or full git SHA). Anything else is rejected
// before prefix matching so garbage like "94185cd-not-a-sha" cannot match a
// version suffix by accident.
var shaRegexp = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// ValidSha reports whether sha is a short or full hexadecimal commit SHA.
func ValidSha(sha string) bool {
	return shaRegexp.MatchString(sha)
}

// FindBySha returns the install count for the version built from the given
// commit SHA. Accepts either a full 40-char or a short SHA: the version's
// git-describe suffix and the given SHA match when one is a prefix of the
// other. Returns nil for SHAs that are not hexadecimal.
func (s *OperatorStatus) FindBySha(sha string) *VersionInstall {
	if !ValidSha(sha) {
		return nil
	}
	for i := range s.Versions {
		m := versionShaRegexp.FindStringSubmatch(s.Versions[i].Version)
		if m == nil {
			continue
		}
		versionSha := m[1]
		if strings.HasPrefix(versionSha, sha) || strings.HasPrefix(sha, versionSha) {
			return &s.Versions[i]
		}
	}
	return nil
}

// labelValueRegexp is the allow-list for values interpolated into PromQL label
// matchers. Operator names and channels are lowercase alphanumerics and
// hyphens; anything else (quotes, alternation, backslashes) is rejected rather
// than escaped, so user input can never alter the query syntax.
var labelValueRegexp = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

func validateLabelValues(names []string, channel string) error {
	for _, name := range names {
		if !labelValueRegexp.MatchString(name) {
			return fmt.Errorf("invalid operator name %q: must be lowercase alphanumeric with hyphens", name)
		}
	}
	if !labelValueRegexp.MatchString(channel) {
		return fmt.Errorf("invalid channel %q: must be lowercase alphanumeric with hyphens", channel)
	}
	return nil
}

// QueryOperatorStatus fetches the rollout-relevant sre:operators recording
// rules for the given operators (all operators when names is empty).
func QueryOperatorStatus(ctx context.Context, c *Client, names []string, channel string) ([]OperatorStatus, error) {
	if err := validateLabelValues(names, channel); err != nil {
		return nil, err
	}

	nameMatcher := ".*"
	if len(names) > 0 {
		nameMatcher = "^(" + strings.Join(names, "|") + ")$"
	}
	labelMatcher := fmt.Sprintf(`{name=~"%s",channel=~"%s"}`, nameMatcher, channel)

	statuses := map[string]*OperatorStatus{}
	get := func(name string) *OperatorStatus {
		s, ok := statuses[name]
		if !ok {
			s = &OperatorStatus{Name: name}
			statuses[name] = s
		}
		return s
	}

	// Successful installs per version.
	vector, err := c.Query(ctx, fmt.Sprintf(
		`max by (name, version) (sre:operators:succeeded:total:by_version%s)`, labelMatcher))
	if err != nil {
		return nil, err
	}
	for _, sample := range vector {
		s := get(string(sample.Metric["name"]))
		s.Versions = append(s.Versions, VersionInstall{
			Version: string(sample.Metric["version"]),
			Count:   float64(sample.Value),
		})
	}

	// Total installs over the last 7 days.
	vector, err = c.Query(ctx, fmt.Sprintf(
		`sum by (name) (sre:operators:total:over_7d%s)`, labelMatcher))
	if err != nil {
		return nil, err
	}
	for _, sample := range vector {
		get(string(sample.Metric["name"])).Installs7d = float64(sample.Value)
	}

	// Failed installs.
	vector, err = c.Query(ctx, fmt.Sprintf(
		`sum by (name) (sre:operators:failed:total%s)`, labelMatcher))
	if err != nil {
		return nil, err
	}
	for _, sample := range vector {
		get(string(sample.Metric["name"])).Failed = float64(sample.Value)
	}

	// Missing installs (deployment not even attempted).
	vector, err = c.Query(ctx, fmt.Sprintf(
		`sum by (name) (sre:operators:missing:total%s)`, labelMatcher))
	if err != nil {
		return nil, err
	}
	for _, sample := range vector {
		get(string(sample.Metric["name"])).Missing = float64(sample.Value)
	}

	result := make([]OperatorStatus, 0, len(statuses))
	for _, s := range statuses {
		sort.Slice(s.Versions, func(i, j int) bool { return s.Versions[i].Count > s.Versions[j].Count })
		result = append(result, *s)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}
