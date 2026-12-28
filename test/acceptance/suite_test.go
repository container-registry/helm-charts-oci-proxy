//go:build acceptance

// Package acceptance holds the executable specification of docs/image-proxying-reference.md.
// Run it with: go test -tags acceptance ./test/acceptance/...
package acceptance

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/cucumber/godog"
)

const defaultTags = "~@network && ~@harbor"

var opts = godog.Options{
	Format:      "pretty",
	Paths:       []string{"features"},
	Strict:      true,
	Concurrency: 1,
}

func init() {
	godog.BindFlags("godog.", flag.CommandLine, &opts)
}

// suite is shared by every scenario and built once in TestMain.
var suite struct {
	dir      string
	repoRoot string
	proxyBin string
	ca       *testCA
	charts   *chartRepos
}

func TestMain(m *testing.M) {
	flag.Parse()
	if err := setupSuite(); err != nil {
		fmt.Fprintln(os.Stderr, "acceptance setup:", err)
		os.Exit(2)
	}
	code := m.Run()
	suite.charts.close()
	if os.Getenv("ACCEPTANCE_KEEP") == "" {
		os.RemoveAll(suite.dir)
	}
	os.Exit(code)
}

func setupSuite() error {
	var err error
	if suite.dir, err = os.MkdirTemp("", "chartproxy-acceptance-"); err != nil {
		return err
	}
	if suite.repoRoot, err = filepath.Abs("../.."); err != nil {
		return err
	}
	suite.proxyBin = filepath.Join(suite.dir, "proxy")
	build := exec.Command("go", "build", "-tags", "acceptance", "-o", suite.proxyBin, "./test/acceptance/proxybin")
	build.Dir = suite.repoRoot
	if out, err := build.CombinedOutput(); err != nil {
		return fmt.Errorf("go build: %v\n%s", err, out)
	}
	if suite.ca, err = newTestCA(suite.dir); err != nil {
		return err
	}
	suite.charts, err = newChartRepos(filepath.Join(suite.dir, "charts"))
	return err
}

func TestFeatures(t *testing.T) {
	o := opts
	if o.Tags == "" {
		o.Tags = os.Getenv("ACCEPTANCE_TAGS")
	}
	if o.Tags == "" {
		o.Tags = defaultTags
	}
	o.TestingT = t
	status := godog.TestSuite{
		Name:                "image-proxying",
		ScenarioInitializer: initScenario,
		Options:             &o,
	}.Run()
	if status != 0 {
		t.Fatalf("godog exited with status %d", status)
	}
}
