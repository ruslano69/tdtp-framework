package main

// v1_flag_parity_test.go — every flag a v1 command reads must exist on the
// v2 command that replaces it. v1 keeps that list in flagscope.go
// (commandFlags); this test reads the file, so a flag added to v1 and not
// ported fails here instead of being found by a user.

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// v1CommandToV2 maps the v1 verb to its v2 command when the name differs.
var v1CommandToV2 = map[string]string{
	"list-views": "list", // --list-views is `list --views`
}

// v1FlagToV2 maps a v1 flag to the v2 flag that replaces it, per v1 command.
var v1FlagToV2 = map[string]map[string]string{
	"list-views": {"list-views": "views"},
	"merge":      {"merge-strategy": "strategy"},
}

// v1FlagsNotInV2 lists flags that are absent on purpose. Each needs a reason.
var v1FlagsNotInV2 = map[string]string{
	"enc13": "v1.3 whole-packet encryption is not written by v2; only v1.5 section-level",
}

// v1FlagsNeverRead are listed in v1's allowlist for a command that does not
// read them.
var v1FlagsNeverRead = map[string]map[string]bool{
	"import-xlsx": {"table": true}, // the table name comes from the file
}

var globalOrShort = map[string]bool{
	"config": true, "license": true, "quiet": true, "version": true, "h": true, "help": true, "json": true,
}

func TestV1FlagsExistInV2(t *testing.T) {
	raw, err := os.ReadFile("../tdtpcli/flagscope.go")
	if err != nil {
		t.Skipf("v1 sources not available: %v", err)
	}
	src := string(raw)
	i := strings.Index(src, "var commandFlags")
	if i < 0 {
		t.Fatal("commandFlags not found in v1 flagscope.go")
	}
	src = src[i:]
	if j := strings.Index(src, "\n}\n"); j > 0 {
		src = src[:j]
	}
	lineRe := regexp.MustCompile(`^\s*"([a-z-]+)":\s*\{(.*)\},?\s*$`)
	nameRe := regexp.MustCompile(`"([^"]+)"`)

	app := NewApp()

	checked := 0
	for _, line := range strings.Split(src, "\n") {
		m := lineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		v1Cmd := m[1]
		v2Name := v1Cmd
		if n, ok := v1CommandToV2[v1Cmd]; ok {
			v2Name = n
		}
		if strings.HasPrefix(v1Cmd, "create-config") {
			v2Name = "init-config"
		}
		cmd, ok := app.commands[v2Name]
		if !ok {
			t.Errorf("v1 command %q has no v2 command %q", v1Cmd, v2Name)
			continue
		}
		fs := cmd.Flags()
		for _, f := range nameRe.FindAllStringSubmatch(m[2], -1) {
			flag := f[1]
			if flag == v1Cmd || globalOrShort[flag] {
				continue // the verb itself or a global
			}
			if len(flag) == 1 {
				checked++
				if fs.ShorthandLookup(flag) == nil {
					t.Errorf("v1 `%s` reads -%s but v2 `%s` has no -%s", v1Cmd, flag, v2Name, flag)
				}
				continue
			}
			if _, skip := v1FlagsNotInV2[flag]; skip || v1FlagsNeverRead[v1Cmd][flag] {
				continue
			}
			want := flag
			if r, ok := v1FlagToV2[v1Cmd][flag]; ok {
				want = r
			}
			checked++
			if fs.Lookup(want) == nil {
				t.Errorf("v1 `%s` reads --%s but v2 `%s` has no --%s", v1Cmd, flag, v2Name, want)
			}
		}
	}
	if checked < 150 {
		t.Errorf("only %d flags checked: parser of flagscope.go has probably broken", checked)
	}
}
