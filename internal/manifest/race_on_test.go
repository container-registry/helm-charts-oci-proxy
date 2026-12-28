//go:build race

package manifest

// raceSlowdown scales the time bounds of tests; the race detector makes
// these inputs about 15 times slower.
const raceSlowdown = 20
