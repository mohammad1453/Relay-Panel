package xui

import "testing"

func TestParseSnapshot(t *testing.T) {
	raw := []byte(`{"version":1,"revision":"abc","clients":[{"id":1,"inboundId":1,"email":"ali","up":5,"down":7,"total":0}],
		"onlineEmails":["ali"],"onlineTree":{"node-a":["ali","sara"]}}`)
	snap, ok := parseSnapshot(raw)
	if !ok || snap.Revision != "abc" || snap.Traffic["ali"] != [2]int64{5, 7} || len(snap.Online) != 2 {
		t.Fatalf("%+v %v", snap, ok)
	}
	for _, bad := range []string{`{"version":2,"revision":"a","clients":[]}`, `{"version":1,"revision":"","clients":[]}`,
		`{"version":1,"revision":"a"}`, `{"version":1,"revision":"a","clients":[{"email":"x","up":1}]}`, `[]`} {
		if _, ok := parseSnapshot([]byte(bad)); ok {
			t.Fatalf("accepted %s", bad)
		}
	}
}
