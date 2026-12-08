package fastloader

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestHooks(t *testing.T) {
	t.Run("a user's build of fastloader inlines every test hook away", func(t *testing.T) {
		repoRoot, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		consumerDir := t.TempDir()
		consumerFiles := map[string]string{
			"go.mod": "module consumer\n\ngo 1.25\n\nrequire github.com/tryoasnafi/fastloader v0.0.0\n\n" +
				"replace github.com/tryoasnafi/fastloader => " + repoRoot + "\n",
			"main.go": `package main

import (
	"context"
	"fmt"

	"github.com/tryoasnafi/fastloader"
)

func main() {
	l := fastloader.New(fastloader.Config[int, string]{Fetch: func(_ context.Context, keys []int) ([]string, []error) {
		return make([]string, len(keys)), nil
	}})
	ctx := context.Background()
	h := l.Begin(ctx)
	h.Prime(0, "")
	fmt.Println(h.Load(ctx, 1))
	fmt.Println(h.LoadAll(ctx, []int{2, 3}))
}
`,
		}
		for name, content := range consumerFiles {
			if err := os.WriteFile(filepath.Join(consumerDir, name), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		exe := filepath.Join(consumerDir, "consumer")
		build := exec.Command("go", "build", "-o", exe, ".")
		build.Dir = consumerDir
		build.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off")
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		disassembly, err := exec.Command("go", "tool", "objdump", exe).Output()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(disassembly, []byte("fastloader.(*requestState[go.shape.int,go.shape.string]).resolve(SB)")) {
			t.Fatal("the consumer binary holds no fastloader instantiation to inspect")
		}
		if n := bytes.Count(disassembly, []byte("CALL github.com/tryoasnafi/fastloader.hook")); n != 0 {
			t.Fatalf("%d calls to test hooks survived inlining", n)
		}
	})
}
