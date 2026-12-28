//go:build race

package images

// raceSlowdown scales the time bounds of tests; the race detector makes
// these inputs about 15 times slower.
const raceSlowdown = 20
