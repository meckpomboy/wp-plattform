package sites

import (
	"context"
	"strings"
	"testing"

	"github.com/meckpomboy/wp-plattform/internal/jobs"
)

func TestCheckUser(t *testing.T) {
	users := []User{{ID: "1", Login: "chef", Roles: "administrator"}, {ID: "2", Login: "red", Roles: "editor"}}
	roles := []Role{{Slug: "administrator"}, {Slug: "editor"}}
	for name, c := range map[string]struct {
		change UserChange
		ok     bool
	}{
		"create":            {UserChange{Action: "create", Login: "neu", Email: "neu@example.com", Role: "editor"}, true},
		"option as login":   {UserChange{Action: "create", Login: "--role", Email: "neu@example.com", Role: "editor"}, false},
		"option as email":   {UserChange{Action: "create", Login: "neu", Email: "-x@example.com", Role: "editor"}, false},
		"unknown role":      {UserChange{Action: "create", Login: "neu", Email: "neu@example.com", Role: "owner"}, false},
		"password":          {UserChange{Action: "password", ID: "2"}, true},
		"unknown user":      {UserChange{Action: "password", ID: "9"}, false},
		"demote last admin": {UserChange{Action: "role", ID: "1", Role: "editor"}, false},
		"delete last admin": {UserChange{Action: "delete", ID: "1", Reassign: "2"}, false},
		"delete":            {UserChange{Action: "delete", ID: "2", Reassign: "1"}, true},
		"delete no heir":    {UserChange{Action: "delete", ID: "2", Reassign: "2"}, false},
	} {
		if err := CheckUser(c.change, users, roles); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestUpdateNeedsBackupFirst(t *testing.T) {
	r := &recorder{}
	s, _ := runCreate(t, r)
	r.failOn = "mariadb-dump"
	id, err := s.Update(context.Background(), 1, "plugin", "akismet")
	if err != nil {
		t.Fatal(err)
	}
	if job := wait(t, s.queue, id); job.Status != jobs.Failed || strings.Contains(r.args(), "plugin update") {
		t.Fatal("update must not run without a backup", job.Log)
	}

	r.failOn = ""
	id, err = s.Update(context.Background(), 1, "plugin", "akismet")
	if err != nil {
		t.Fatal(err)
	}
	if job := wait(t, s.queue, id); job.Status != jobs.Done || !strings.Contains(r.args(), "wp plugin update akismet") {
		t.Fatal(job.Log)
	}
	for _, bad := range [][2]string{{"plugin", "--all"}, {"plugin-delete", ""}, {"eval", "x"}} {
		if _, err := s.Update(context.Background(), 1, bad[0], bad[1]); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
}

func TestDecodeList(t *testing.T) {
	for _, out := range []string{
		`[{"name":"a"}]`,
		"Deprecated: x in /var/www [line 3]\n" + `[{"name":"a"}]`,
		`<br />[05-Dec] notice [{"name":"a"}]` + "\nWarning: later",
	} {
		var list []Extension
		if err := decodeList(out, &list); err != nil || len(list) != 1 || list[0].Name != "a" {
			t.Errorf("%q: %v %v", out, list, err)
		}
	}
	var list []Extension
	if err := decodeList("Success: nothing", &list); err == nil {
		t.Error("text accepted")
	}
}

func TestMustUseEntryIsReadable(t *testing.T) {
	var list []Extension
	err := decodeList(`[{"name":"a","status":"active","update":"available"},{"name":"wpp-staging","status":"must-use","update":false,"version":""}]`, &list)
	if err != nil || len(list) != 2 || !list[0].HasUpdate() || list[1].HasUpdate() {
		t.Fatal(list, err)
	}
}
