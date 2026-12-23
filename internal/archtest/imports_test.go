// Package archtest enforces the import rules in
// docs/06-development/repository-structure.md.
package archtest

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/coxess/forgecloud/"

// violation returns why file (slash path from the repository root) must not
// import imp, or an empty string.
func violation(file, imp string) string {
	local, isLocal := strings.CutPrefix(imp, module)
	in := func(dir string) bool { return strings.HasPrefix(file, dir+"/") }
	of := func(dir string) bool { return isLocal && (local == dir || strings.HasPrefix(local, dir+"/")) }

	switch {
	case imp == "github.com/docker/docker" || strings.HasPrefix(imp, "github.com/docker/docker/"):
		return "github.com/docker/docker is deprecated, use github.com/moby/moby/client"
	case strings.HasPrefix(imp, "github.com/moby/moby") && !in("internal/agent/dockerx"):
		return "only internal/agent/dockerx may import Moby"
	case (in("internal/server") || in("cmd/forgecloud-server")) && of("internal/agent"):
		return "the server must not import the agent"
	case (in("internal/agent") || in("cmd/forgecloud-agent")) && (of("internal/server") || of("internal/gen/dbgen")):
		return "the agent must not import server code"
	case in("internal/shared") && (of("internal/server") || of("internal/agent")):
		return "shared code must not import either side"
	case of("internal/gen/dbgen") && !strings.HasPrefix(path.Base(file), "store") && !in("internal/gen/dbgen"):
		return "only store*.go files may use generated queries"
	case in("internal/server/httpapi") && strings.HasPrefix(imp, "github.com/jackc/pgx"):
		return "httpapi must not import the database driver"
	}
	return ""
}

func TestImportRules(t *testing.T) {
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); p != root && (strings.HasPrefix(n, ".") || n == "web" || n == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		f, err := parser.ParseFile(fset, p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range f.Imports {
			imp, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if why := violation(rel, imp); why != "" {
				t.Errorf("%s imports %s: %s", rel, imp, why)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The rules themselves are tested, so that a broken rule cannot pass silently.
func TestViolationsAreDetected(t *testing.T) {
	bad := [][2]string{
		{"internal/agent/build/a.go", "github.com/docker/docker/client"},
		{"internal/agent/deploy/a.go", "github.com/moby/moby/client"},
		{"internal/server/apps/a.go", module + "internal/agent/policy"},
		{"internal/agent/jobs/a.go", module + "internal/server/jobs"},
		{"internal/shared/pki/a.go", module + "internal/server/secrets"},
		{"internal/server/identity/service.go", module + "internal/gen/dbgen"},
		{"internal/server/httpapi/store.go", "github.com/jackc/pgx/v5/pgxpool"},
	}
	for _, c := range bad {
		if violation(c[0], c[1]) == "" {
			t.Errorf("%s importing %s was allowed", c[0], c[1])
		}
	}
	good := [][2]string{
		{"internal/agent/dockerx/a.go", "github.com/moby/moby/client"},
		{"internal/server/identity/store.go", module + "internal/gen/dbgen"},
		{"internal/server/identity/store_test.go", module + "internal/gen/dbgen"},
		{"internal/agent/connection/a.go", module + "internal/shared/pki"},
	}
	for _, c := range good {
		if why := violation(c[0], c[1]); why != "" {
			t.Errorf("%s importing %s was refused: %s", c[0], c[1], why)
		}
	}
}
