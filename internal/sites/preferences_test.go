package sites

import "testing"

func TestPreferencesValidate(t *testing.T) {
	good := Preferences{ACMEEmail: "a@example.com", KeepDaily: 7, MemLimit: 512}
	if err := good.validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Preferences{
		{ACMEEmail: "x y", KeepDaily: 7, MemLimit: 512},
		{BackupHour: -1, KeepDaily: 7, MemLimit: 512},
		{KeepDaily: 0, MemLimit: 512},
		{KeepDaily: 7, KeepWeekly: -1, MemLimit: 512},
		{KeepDaily: 7, MemLimit: 64},
	} {
		if bad.validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}
