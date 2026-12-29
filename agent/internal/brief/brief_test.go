package brief

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
)

const sample = `{"devices":5,"services":2,"sources":{"wan":"ok","devices":"paused","ips":"ok","nav":"stale","status":"ok","ac":"unavailable","pve":"denied","nas":"ok","ha":"pending","version":"ok","configs":"unconfigured","proxies":"ok","connections":"ok"},"hours":[{"time":3600000,"upload":123,"download":456},{"time":10800000,"upload":77,"download":44}]}`
const initLine = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","clientInfo":{"name":"do-not-echo","version":"0"},"capabilities":{}}}`
const readyLine = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
const listLine = `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`
const callLine = `{"jsonrpc":"2.0","id":"rpc-3","method":"tools/call","params":{"name":"household_summary","arguments":{}}}`

func TestBriefMCP(t *testing.T) {
	input := strings.Join([]string{initLine, readyLine, listLine, callLine, `{"jsonrpc":"2.0","id":4,"method":"ping"}`, callLine}, "\n")
	var out bytes.Buffer
	if err := Serve(strings.NewReader(sample), strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 5 || !strings.Contains(lines[0], "2025-11-25") || !strings.Contains(lines[1], "readOnlyHint") || !strings.Contains(lines[1], toolName) || lines[2] != lines[4] || !strings.Contains(lines[3], `"result":{}`) {
		t.Fatal("unexpected handshake, list, or repeated response")
	}
	for _, private := range []string{"do-not-echo", "3600000", "10800000", "456", "123", "hours", "paths"} {
		if strings.Contains(out.String(), private) {
			t.Fatalf("leaked %s", private)
		}
	}
	var response struct {
		ID     string
		Result struct{ Content []struct{ Text string } }
	}
	if json.Unmarshal([]byte(lines[2]), &response) != nil || response.ID != "rpc-3" || len(response.Result.Content) != 1 {
		t.Fatal("invalid content")
	}
	var s summary
	if json.Unmarshal([]byte(response.Result.Content[0].Text), &s) != nil || s.Devices != 5 || s.Services != 2 || s.HourBuckets != 2 || s.Upload == nil || *s.Upload != 200 || s.Download == nil || *s.Download != 500 || s.Sources["pve"] != "denied" {
		t.Fatal("wrong aggregated values")
	}
}

func TestBriefUnknownIsNotZero(t *testing.T) {
	prefix, _, _ := strings.Cut(sample, `"hours":`)
	s, err := load(strings.NewReader(prefix + `"hours":[]}`))
	if err != nil || s.Upload != nil || s.Download != nil || s.HourBuckets != 0 {
		t.Fatal("invented data")
	}
	s, err = load(strings.NewReader(prefix + `"hours":[{"time":3600000,"upload":0,"download":0}]}`))
	if err != nil || s.Upload == nil || *s.Upload != 0 || s.Download == nil || *s.Download != 0 {
		t.Fatal("lost observed zero")
	}
}

func TestBriefRejectUnsafeExport(t *testing.T) {
	for _, pair := range [][2]string{
		{`"devices":5`, `"Devices":5`},
		{`"devices":5`, `"devices":5,"devices":6`},
		{`"services":2`, `"services":null`},
		{`"services":2`, `"services":1000001`},
		{`"services":2`, `"services":2,"labels":"do-not-echo"`},
		{`"wan":"ok"`, `"wan":"do-not-echo"`},
		{`"ac":"unavailable",`, ``},
		{`"nas":"ok"`, `"nas":"ok","host":"secret"`},
		{`"upload":123`, `"upload":18446744073709551615`},
		{`"upload":123`, `"upload":-1`},
		{`"download":456`, `"download":"456"`},
		{`"download":456`, `"download":4.5`},
		{`"download":456`, `"download":1,"mac":"do-not-echo"`},
		{`"time":10800000`, `"time":3600000`},
		{`"time":3600000`, `"time":3600001`},
		{`"time":3600000`, `"time":3600000,"time":7200000`},
		{`"hours"`, `"events"`},
		{sample, sample + "{}"},
		{sample, sample + strings.Repeat(" ", maxExport)},
		{sample, "\xff"},
	} {
		var out bytes.Buffer
		err := Serve(strings.NewReader(strings.Replace(sample, pair[0], pair[1], 1)), strings.NewReader(initLine), &out)
		if err != invalid || out.Len() != 0 {
			t.Fatalf("accepted invalid field %s", pair[0])
		}
	}
}

func TestBriefProtocolBoundaries(t *testing.T) {
	c := connection{}
	check := func(line string, code int) {
		t.Helper()
		result := c.dispatch([]byte(line))
		b, err := json.Marshal(result)
		if err != nil || strings.Contains(string(b), "do-not-echo") || !strings.Contains(string(b), fmt.Sprintf(`"code":%d`, code)) {
			t.Fatalf("wrong refusal %s", b)
		}
	}
	check(callLine, -32002)
	check("{", -32700)
	check("[]", -32600)
	check(strings.Replace(initLine, `"id":1`, `"id":null`, 1), -32600)
	check(strings.Replace(initLine, `"id":1`, `"id":1,"id":2`, 1), -32600)
	check(strings.Replace(initLine, `"capabilities":{}`, `"capabilities":false`, 1), -32602)
	c.dispatch([]byte(initLine))
	check(listLine, -32002)
	c.dispatch([]byte(readyLine))
	check(initLine, -32602)
	check(strings.Replace(callLine, toolName, "do-not-echo", 1), -32602)
	check(strings.Replace(callLine, "{}", "null", 1), -32602)
	check(strings.Replace(callLine, "{}", `{"file":"do-not-echo"}`, 1), -32602)
	check(strings.Replace(callLine, `"arguments":{}`, `"command":"do-not-echo"`, 1), -32602)
	check(strings.Replace(callLine, "tools/call", "resources/read", 1), -32601)
	check(strings.Replace(callLine, "tools/call", "do-not-echo", 1), -32601)
	if err := Serve(strings.NewReader(sample), strings.NewReader(strings.Repeat("x", 20000)), io.Discard); err == nil {
		t.Fatal("oversized frame accepted")
	}
}
