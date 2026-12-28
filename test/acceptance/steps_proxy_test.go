//go:build acceptance

package acceptance

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cucumber/godog"
)

// envList matches settings written as in docker run -e: NAME=value pairs
// separated by spaces. A value may contain "=", as IMAGE_MIRRORS does.
const envList = `((?:[A-Z][A-Z0-9_]*=\S*\s*)+)`

func parseEnv(s string) map[string]string {
	env := map[string]string{}
	for _, f := range strings.Fields(s) {
		k, v, _ := strings.Cut(f, "=")
		env[k] = v
	}
	return env
}

func merge(maps ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func registerProxySteps(sc *godog.ScenarioContext, w *world) {
	runWith := func(env map[string]string) error {
		if err := w.startProxy(env); err != nil {
			return err
		}
		return w.proxyReady()
	}
	harborEnv := func(user, pass string) map[string]string {
		return map[string]string{
			"REWRITE_IMAGES":  "true",
			"HARBOR_URL":      w.harbor.base,
			"HARBOR_USERNAME": user,
			"HARBOR_PASSWORD": pass,
		}
	}

	sc.Step(`^the chart repositories of the user guide are served$`, func() error {
		if suite.charts == nil || suite.charts.srv == nil {
			return fmt.Errorf("chart repositories are not running")
		}
		return nil
	})
	sc.Step(`^the proxy runs with `+envList+`$`, func(s string) error { return runWith(parseEnv(s)) })
	sc.Step(`^the proxy runs without image rewriting$`, func() error { return runWith(nil) })
	sc.Step(`^the proxy runs with Harbor discovery$`, func() error {
		return runWith(harborEnv(w.harbor.robotUser, w.harbor.robotPass))
	})
	sc.Step(`^the proxy runs with Harbor discovery and `+envList+`$`, func(s string) error {
		return runWith(merge(harborEnv(w.harbor.robotUser, w.harbor.robotPass), parseEnv(s)))
	})
	sc.Step(`^the proxy runs with Harbor administrator credentials and `+envList+`$`, func(s string) error {
		return runWith(merge(harborEnv(w.harbor.adminUser, w.harbor.adminPass), parseEnv(s)))
	})
	sc.Step(`^the proxy is restarted with `+envList+`$`, func(s string) error { return runWith(parseEnv(s)) })
	sc.Step(`^the proxy is restarted without image rewriting$`, func() error { return runWith(nil) })
	sc.Step(`^the proxy is restarted with the same settings$`, func() error {
		if w.proxy == nil {
			return fmt.Errorf("no proxy ran before")
		}
		return runWith(w.proxy.env)
	})
	sc.Step(`^I start the proxy with `+envList+`$`, func(s string) error { return w.startProxy(parseEnv(s)) })
	sc.Step(`^I start the proxy with:$`, func(t *godog.Table) error {
		env := map[string]string{}
		for _, row := range t.Rows {
			if len(row.Cells) != 2 {
				return fmt.Errorf("want | NAME | value | rows")
			}
			env[row.Cells[0].Value] = row.Cells[1].Value
		}
		return w.startProxy(env)
	})
	sc.Step(`^the proxy does not start$`, func() error { return w.proxyExits(5 * time.Second) })

	sc.Step(`^the log names "([^"]*)"$`, func(s string) error {
		if !strings.Contains(w.proxyLog(), w.expand(s)) {
			return fmt.Errorf("the log does not name %q:\n%s", s, w.proxyLog())
		}
		return nil
	})
	sc.Step(`^the log has a warning that names "([^"]*)"$`, func(s string) error {
		for _, l := range strings.Split(w.proxyLog(), "\n") {
			if strings.Contains(l, s) && strings.Contains(strings.ToLower(l), "warn") {
				return nil
			}
		}
		return fmt.Errorf("no log line contains both %q and \"warn\":\n%s", s, w.proxyLog())
	})
	sc.Step(`^the log contains no "([^"]*)"$`, func(s string) error {
		for _, l := range strings.Split(w.proxyLog(), "\n") {
			if strings.Contains(strings.ToLower(l), strings.ToLower(s)) {
				return fmt.Errorf("log line contains %q: %s", s, l)
			}
		}
		return nil
	})
	sc.Step(`^the log has one line for "([^"]*)" with its counts, not one line per image$`, func(chart string) error {
		entries, err := w.entries("rewritten")
		if err != nil {
			return err
		}
		count := strconv.Itoa(len(entries))
		countRe := regexp.MustCompile(`(^|\D)` + count + ` rewritten\b`)
		var chartLines []string
		for _, l := range strings.Split(w.proxyLog(), "\n") {
			for _, e := range entries {
				if strings.Contains(l, e.From) || strings.Contains(l, e.To) {
					return fmt.Errorf("log line names an image: %s", l)
				}
			}
			if strings.Contains(l, chart) && countRe.MatchString(l) {
				chartLines = append(chartLines, l)
			}
		}
		if len(chartLines) != 1 {
			return fmt.Errorf("want 1 log line naming %q with the count %s, got %d:\n%s", chart, count, len(chartLines), w.proxyLog())
		}
		return nil
	})

	sc.Step(`^the counter "([^"]*)" is (\d+)$`, func(name string, want int64) error {
		got, err := w.counter(name)
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("%s = %d, want %d", name, got, want)
		}
		return nil
	})
	atLeast := func(name string, want int64) error {
		got, err := w.counter(name)
		if err != nil {
			return err
		}
		if got < want {
			return fmt.Errorf("%s = %d, want at least %d", name, got, want)
		}
		return nil
	}
	sc.Step(`^the counter "([^"]*)" is at least (\d+)$`, atLeast)
	sc.Step(`^within (\d+) seconds the counter "([^"]*)" is at least (\d+)$`, func(sec int, name string, want int64) error {
		return within(time.Duration(sec)*time.Second, func() error { return atLeast(name, want) })
	})
	sc.Step(`^I note the counter "([^"]*)"$`, func(name string) error {
		n, err := w.counter(name)
		w.noted[name] = n
		return err
	})
	sc.Step(`^the counter "([^"]*)" has increased$`, func(name string) error {
		got, err := w.counter(name)
		if err != nil {
			return err
		}
		if got <= w.noted[name] {
			return fmt.Errorf("%s = %d, noted %d before", name, got, w.noted[name])
		}
		return nil
	})
	unchanged := func(name string) error {
		got, err := w.counter(name)
		if err != nil {
			return err
		}
		if got != w.noted[name] {
			return fmt.Errorf("%s = %d, noted %d before", name, got, w.noted[name])
		}
		return nil
	}
	sc.Step(`^the counter "([^"]*)" is unchanged$`, unchanged)
	// A failure counted when a background request returns can lag the
	// counter of started requests, so the check waits for those to end.
	sc.Step(`^after (\d+) seconds the counter "([^"]*)" is unchanged$`, func(sec int, name string) error {
		time.Sleep(time.Duration(sec) * time.Second)
		return unchanged(name)
	})
	sc.Step(`^the counters (.+) are published$`, func(list string) error {
		vars, err := w.counters()
		if err != nil {
			return err
		}
		var missing []string
		for _, n := range strings.FieldsFunc(strings.ReplaceAll(list, " and ", ","), func(r rune) bool { return r == ',' || r == ' ' }) {
			if _, ok := vars[n]; !ok {
				missing = append(missing, n)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("not published on /debug/vars: %s", strings.Join(missing, ", "))
		}
		return nil
	})
	sc.Step(`^I wait (\d+) seconds?$`, func(sec int) error {
		time.Sleep(time.Duration(sec) * time.Second)
		return nil
	})
}
