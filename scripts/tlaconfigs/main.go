// Command tlaconfigs writes every TLC config for spec/tla/batch/Batch.tla and
// spec/tla/loader/Loader.tla from the tables in batch.go and loader.go, so each spec's configs stay
// one list to read. It deletes the .cfg files beside each spec first.
//
//	go run ./scripts/tlaconfigs   # from the repository root
package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// config is one .cfg file. tlc_check.sh reads the expect and unreachable lines.
type config struct {
	name        string
	expect      string
	unreachable []string
	comment     string
	constants   []constant
	// checks follow SPECIFICATION Spec: INVARIANT, PROPERTY and CHECK_DEADLOCK lines.
	checks []string
}

type constant struct {
	name  string
	value string
}

func tlaBool(b bool) string {
	if b {
		return "TRUE"
	}
	return "FALSE"
}

func tlaSet(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = `"` + v + `"`
	}
	return "{" + strings.Join(quoted, ", ") + "}"
}

func (cfg config) render() string {
	lines := []string{`\* expect: ` + cfg.expect}
	if len(cfg.unreachable) > 0 {
		lines = append(lines, `\* unreachable: `+strings.Join(cfg.unreachable, ", "))
	}
	lines = append(lines, `\* `+cfg.comment, "CONSTANTS")
	for _, c := range cfg.constants {
		lines = append(lines, "    "+c.name+" = "+c.value)
	}
	lines = append(lines, "SPECIFICATION Spec")
	lines = append(lines, cfg.checks...)
	return strings.Join(lines, "\n") + "\n"
}

func write(dir, spec string, configs []config) {
	if _, err := os.Stat(filepath.Join(dir, spec)); err != nil {
		log.Fatalf("run from the repository root: %v", err)
	}
	old, err := filepath.Glob(filepath.Join(dir, "*.cfg"))
	if err != nil {
		log.Fatal(err)
	}
	for _, path := range old {
		if err := os.Remove(path); err != nil {
			log.Fatal(err)
		}
	}
	for _, cfg := range configs {
		if err := os.WriteFile(filepath.Join(dir, cfg.name+".cfg"), []byte(cfg.render()), 0o644); err != nil {
			log.Fatal(err)
		}
	}
	fmt.Printf("wrote %d configs to %s\n", len(configs), dir)
}

func main() {
	write("spec/tla/batch", "Batch.tla", batchConfigs)
	write("spec/tla/loader", "Loader.tla", loaderConfigs)
}
