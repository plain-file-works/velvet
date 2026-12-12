package app

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"reflect"
	"velvet/internal/tui"
)

// TestKilledWriter checks lock exclusion and recovery of the last streamed checkpoint after
// forcibly stopping a writer.
func TestKilledWriter(t *testing.T) {
	if path := os.Getenv("AC_TEST_BUNDLE"); path != "" {
		s, e := openSession(path)
		if e != nil {
			t.Fatal(e)
		}
		if e = s.message("user", "Question", ""); e != nil {
			t.Fatal(e)
		}
		for _, v := range []string{"first", "first second"} {
			if e = s.file.Checkpoint(v); e != nil {
				t.Fatal(e)
			}
		}
		fmt.Println("committed")
		time.Sleep(time.Minute)
		return
	}
	path := filepath.Join(t.TempDir(), "test.acf.zip")
	cmd := exec.Command(os.Args[0], "-test.run=^TestKilledWriter$")
	cmd.Env = append(os.Environ(), "AC_TEST_BUNDLE="+path)
	out, e := cmd.StdoutPipe()
	if e != nil {
		t.Fatal(e)
	}
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	defer cmd.Process.Kill()
	sc := bufio.NewScanner(out)
	if !sc.Scan() || sc.Text() != "committed" {
		t.Fatal("missing checkpoint", sc.Text())
	}
	if s, e := openSession(path); e == nil {
		s.file.Close()
		t.Fatal("second writer accepted")
	}
	b, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	copyPath := filepath.Join(t.TempDir(), "copy.acf.zip")
	if e = os.WriteFile(copyPath, b, 0600); e != nil {
		t.Fatal(e)
	}
	if e = cmd.Process.Kill(); e != nil {
		t.Fatal(e)
	}
	_ = cmd.Wait()
	for _, p := range []string{path, copyPath} {
		s, e := openSession(p)
		if e != nil {
			t.Fatal(e)
		}
		if len(s.lines) != 2 || !reflect.DeepEqual(s.lines[1], tui.Line{Role: "interrupted", Text: "first second"}) || len(s.turns) != 1 {
			t.Fatal("invalid recovered history")
		}
		s.file.Close()
	}
}
