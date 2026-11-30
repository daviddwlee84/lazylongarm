package longarm

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParseForwardList(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "upstream", "forward-list.txt"))
	if err != nil {
		t.Fatal(err)
	}
	fs, err := ParseForwardList(string(data))
	if err != nil || len(fs) != 3 {
		t.Fatalf("%v %+v", err, fs)
	}
	want := Forward{Bind: "127.0.0.1", Local: 13300, Worker: "worker-1", Remote: "localhost:3300", PID: "daemon", Since: "11-30 15:42:18"}
	if !reflect.DeepEqual(fs[0], want) || !fs[0].Daemon() {
		t.Fatalf("%+v", fs[0])
	}
	if fs[2].Bind != "0.0.0.0" || fs[2].PID != "48211" || fs[2].Daemon() {
		t.Fatalf("%+v", fs[2])
	}
	empty, _ := os.ReadFile(filepath.Join("testdata", "upstream", "forward-list-empty.txt"))
	if fs, err := ParseForwardList(string(empty)); err != nil || len(fs) != 0 {
		t.Fatalf("%v %+v", err, fs)
	}
	if fs, err := ParseForwardList(""); err != nil || fs != nil {
		t.Fatalf("%v %+v", err, fs)
	}
	if _, err := ParseForwardList("PORT WORKER\n1 x\n"); err == nil {
		t.Fatal("want header error")
	}
}

func TestForwardArgsAlwaysPassLocal(t *testing.T) {
	if got := ForwardArgs("w1", "3000", 3000, ""); !reflect.DeepEqual(got, []string{"forward", "--bg", "w1", "3000", "3000"}) {
		t.Fatal(got)
	}
	if got := ForwardArgs("w1", "db:5432", 15432, "0.0.0.0"); !reflect.DeepEqual(got, []string{"forward", "--bg", "--bind", "0.0.0.0", "w1", "db:5432", "15432"}) {
		t.Fatal(got)
	}
}
