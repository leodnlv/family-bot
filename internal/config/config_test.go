package config

import "testing"

func TestParseUsers(t *testing.T) {
	users, err := parseUsers(" 111:Leonid , 222:Anna ")
	if err != nil {
		t.Fatal(err)
	}
	if users[111] != "Leonid" || users[222] != "Anna" || len(users) != 2 {
		t.Fatalf("unexpected users: %v", users)
	}

	if users, err := parseUsers(""); err != nil || len(users) != 0 {
		t.Fatalf("empty input: %v %v", users, err)
	}

	for _, bad := range []string{"111", "abc:Leonid", "111:"} {
		if _, err := parseUsers(bad); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}
}
