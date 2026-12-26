package edit

import "testing"

func TestSuspect(t *testing.T) {
	for name, want := range map[string]bool{
		"session": true, "PHPSESSID": true, "X-Api-Key": true, "Authorization": true,
		":authority": false, "Sec-WebSocket-Key": false, "csrf_token": false, "lang": false,
	} {
		if f := (Field{Part: partHeader, Name: name}); f.Suspect() != want {
			t.Errorf("%s: %t", name, !want)
		}
	}
}
