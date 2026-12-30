package projection

import (
	"encoding/json"
	"testing"
)

func TestHomeportFieldsAndServiceBoundaries(t *testing.T) {
	in := map[string]json.RawMessage{
		"nav": json.RawMessage(`{
  "groups":[{"id":"tools","title":"工具"},{"id":"docs","name":"资料","title":"忽略"}],
  "services":[
   {"id":"a","category":"tools","url_lan":"https://books.home.example/nav","visible":true},
   {"id":"b","category":"tools","group":"docs","url":"https://books.home.example/","url_lan":"https://books.home.example/nav","visible":true},
   {"id":"c","category":"tools","visible":true,"url":"http://books.home.example/","url_lan":"https://books.home.example/"},
   {"id":"d","visible":true,"url_lan":"https://books.home.example/"},
   {"id":"e","url_lan":"https://books.home.example/"},
   {"id":"f","visible":true,"display_only":true,"url_lan":"https://books.home.example/"},
   {"id":"g","visible":true,"url_lan":"https://other.home.example/"},
   {"id":"h","visible":true,"url_lan":"https://books.home.example/?private=x","category":"https://unsafe.example/"},
   {"id":"i","visible":false,"url_lan":"https://books.home.example/"},
   {"id":"j","visible":true,"url_lan":"https://books.home.example/"}
  ]}`),
		"status": json.RawMessage(`{"services":[{"id":"a","status":"healthy"},{"id":"d","display_only":true},{"id":"j","disabled":true},{"id":"k","disabled":true}]}`),
	}
	v := project(t, in)
	if len(v.Services) != 8 {
		t.Fatalf("unexpected visible count %d", len(v.Services))
	}
	a, b := v.Services[0], v.Services[1]
	if a.Group != "工具" || a.Status != "healthy" || a.URL != "https://books.home.example/nav" || b.Group != "资料" || b.URL != "https://books.home.example/" || b.Status != "unknown" {
		t.Fatal("wrong aliases or precedence")
	}
	for _, svc := range v.Services[2:] {
		if svc.URL != "" {
			t.Errorf("link should be absent for %s", svc.ID)
		}
	}
	if v.Services[7].Group != "" {
		t.Fatal("unsafe group label")
	}
	closed, err := BuildWithHosts(in, clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, svc := range closed.Services {
		if svc.URL != "" {
			t.Error("no approved authority")
		}
	}
}
