package provider

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestAccNames_fitRailwayLimits checks that every project, environment and
// service name the acceptance tests build fits Railway's 32-character limit
// with the longest run tag CI uses (RAILWAY_TEST_RUN_TAG, four characters
// and a dash). It reads the test sources, so a new name is checked too.
func TestAccNames_fitRailwayLimits(t *testing.T) {
	const longestTag = "zzzz-"
	if !testAccRunTagPattern.MatchString(longestTag) {
		t.Fatalf("the run tag pattern no longer accepts %q; update this test", longestTag)
	}
	if testAccRunTagPattern.MatchString("zzzzz-") || testAccRunTagPattern.MatchString("r50434806844-1-") {
		t.Fatal("the run tag pattern accepts a tag longer than five characters")
	}

	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	callRe := regexp.MustCompile(`testAccName\(\s*"([a-z0-9-]*)"(?:\s*\+\s*acctest\.RandString\((\d+)\))?\s*\)`)
	sprintfRe := regexp.MustCompile(`testAccName\(fmt\.Sprintf\("%d", time\.Now\(\)\.Unix\(\)\)\)`)
	derivedRe := regexp.MustCompile(`"%s(-[a-z0-9-]+)"`)
	appendRe := regexp.MustCompile(`name \+ "(-[a-z0-9-]+)"`)

	var bases []string
	longestDerived := ""
	for _, f := range files {
		src, err := os.ReadFile(f) //nolint:gosec // test sources in this package
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range callRe.FindAllStringSubmatch(string(src), -1) {
			n := 0
			if m[2] != "" {
				if n, err = strconv.Atoi(m[2]); err != nil {
					t.Fatal(err)
				}
			}
			bases = append(bases, m[1]+strings.Repeat("x", n))
		}
		if sprintfRe.Match(src) {
			bases = append(bases, "1797412786") // a Unix time, ten digits
		}
		for _, re := range []*regexp.Regexp{derivedRe, appendRe} {
			for _, m := range re.FindAllStringSubmatch(string(src), -1) {
				if len(m[1]) > len(longestDerived) {
					longestDerived = m[1]
				}
			}
		}
	}
	if len(bases) < 10 {
		t.Fatalf("found only %d testAccName calls; has the naming changed?", len(bases))
	}
	if longestDerived == "" {
		t.Fatal(`found no derived names (such as "<name>-env"); has the naming changed?`)
	}

	for _, b := range bases {
		for _, name := range []string{testAccName(""), "tf-acc-" + longestTag + b, "tf-acc-" + longestTag + b + longestDerived} {
			if len(name) > railwayMaxNameLength {
				t.Errorf("%q is %d characters; Railway allows %d", name, len(name), railwayMaxNameLength)
			}
		}
	}

	// The upgrade test's project: "tf-upg-", the tag, 4 hex digits, and its
	// service names add "-worker".
	if up := "tf-upg-" + longestTag + "abcd" + "-worker"; len(up) > railwayMaxNameLength {
		t.Errorf("upgrade test name %q is %d characters; Railway allows %d", up, len(up), railwayMaxNameLength)
	}
}
