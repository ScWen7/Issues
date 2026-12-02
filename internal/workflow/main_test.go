package workflow_test

import (
	"flag"
	"runtime"
	"testing"
)

func TestMain(m *testing.M) {
	// Each integration test can start several Git processes, database sessions
	// and DAG workers. Leave capacity for those workers and their deadlines.
	// Run parses explicit -parallel flags after this package default.
	if runtime.GOMAXPROCS(0) > 4 {
		flag.Set("test.parallel", "4")
	}
	m.Run()
}
