package drift

import (
	"os"
	"testing"
)

func TestParseFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/plan-moto.json")
	if err != nil {
		t.Fatal(err)
	}
	fs, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 2 {
		t.Fatalf("findings = %d", len(fs))
	}
	b := fs[0]
	if b.Address != "aws_s3_bucket.logs" || b.Type != "aws_s3_bucket" || b.Kind != Modified {
		t.Fatalf("bucket = %+v", b)
	}
	if !hasChange(b, Change{Path: "tags.owner", Before: Absent, After: "bob"}) {
		t.Errorf("bucket changes = %+v", b.Changes)
	}
	for _, c := range b.Changes {
		if c.Path == "tags_all.owner" {
			t.Error("tags_all should be skipped")
		}
	}
	if b.IDs["bucket"] != "demo-logs" || b.IDs["arn"] == "" {
		t.Errorf("ids = %v", b.IDs)
	}
	sg := fs[1]
	if !hasChange(sg, Change{Path: "ingress[0].from_port", Before: Absent, After: "22"}) {
		t.Errorf("sg changes = %+v", sg.Changes)
	}
	for i := 1; i < len(sg.Changes); i++ {
		if sg.Changes[i-1].Path > sg.Changes[i].Path {
			t.Fatal("changes not sorted")
		}
	}
}

func TestParseSensitiveAndDelete(t *testing.T) {
	raw := []byte(`{"resource_drift":[
	 {"address":"aws_db_instance.main","type":"aws_db_instance","change":{"actions":["update"],
	  "before":{"id":"db-1","password":"old","settings":{"token":"a","size":1}},
	  "after":{"id":"db-1","password":"new","settings":{"token":"b","size":2}},
	  "before_sensitive":{"password":true,"settings":{"token":true}},
	  "after_sensitive":{"password":true,"settings":{"token":true}}}},
	 {"address":"local_file.b","type":"local_file","change":{"actions":["delete"],
	  "before":{"id":"x","content":"secret"},"after":null}}
	]}`)
	fs, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	db := fs[0]
	if !hasChange(db, Change{Path: "password", Before: Sensitive, After: Sensitive}) {
		t.Errorf("password not masked: %+v", db.Changes)
	}
	if !hasChange(db, Change{Path: "settings.token", Before: Sensitive, After: Sensitive}) {
		t.Errorf("nested not masked: %+v", db.Changes)
	}
	if !hasChange(db, Change{Path: "settings.size", Before: "1", After: "2"}) {
		t.Errorf("size: %+v", db.Changes)
	}
	del := fs[1]
	if del.Kind != Deleted || len(del.Changes) != 0 || del.IDs["id"] != "x" {
		t.Errorf("deleted = %+v", del)
	}
}

func TestParseEmpty(t *testing.T) {
	fs, err := Parse([]byte(`{"format_version":"1.2"}`))
	if err != nil || fs != nil {
		t.Fatalf("fs=%v err=%v", fs, err)
	}
	if _, err := Parse([]byte(`not json`)); err == nil {
		t.Fatal("expected error")
	}
}

func hasChange(f Finding, want Change) bool {
	for _, c := range f.Changes {
		if c == want {
			return true
		}
	}
	return false
}

func TestParseSensitiveIDsAndEmptyDiff(t *testing.T) {
	fs, err := Parse([]byte(`{"resource_drift":[
	 {"address":"x.secret","type":"x","change":{"actions":["update"],"before":{"id":"SECRET","name":"n","a":1},"after":{"id":"SECRET","name":"n","a":2},"before_sensitive":{"id":true},"after_sensitive":{"id":true}}},
	 {"address":"x.empty","type":"x","change":{"actions":["update"],"before":{"tags":null},"after":{"tags":{}}}},
	 {"address":"x.tags","type":"x","change":{"actions":["update"],"before":{"tags_all":{}},"after":{"tags_all":{"k":"v"}}}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 2 || fs[0].Address != "x.secret" || fs[1].Address != "x.tags" {
		t.Fatalf("findings = %+v", fs)
	}
	if fs[0].IDs["id"] != "" || fs[0].IDs["name"] != "n" {
		t.Errorf("ids = %v", fs[0].IDs)
	}
	if !hasChange(fs[1], Change{Path: "tags_all.k", Before: Absent, After: "v"}) {
		t.Errorf("tags_all change hidden: %+v", fs[1].Changes)
	}
}
