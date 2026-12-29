package brief

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"strconv"
	"unicode/utf8"
)

const toolName = "household_summary"

var versions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}
var stringID = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,96}$`)

type data map[string]any

type connection struct {
	initialized, ready bool
	summary            summary
}

func failure(id any, code int, message string) data {
	return data{"jsonrpc": "2.0", "id": id, "error": data{"code": code, "message": message}}
}
func text(raw json.RawMessage) string {
	var v string
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	return v
}
func requestID(raw json.RawMessage) (any, bool) {
	if i, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
		return i, true
	}
	s := text(raw)
	return s, stringID.MatchString(s)
}
func params(raw json.RawMessage, names ...string) (object, error) {
	if len(raw) == 0 {
		return object{}, nil
	}
	o, err := fields(raw, append(names, "_meta")...)
	if err != nil {
		return nil, err
	}
	if m := o["_meta"]; m != nil && m[0] != '{' {
		return nil, invalid
	}
	return o, nil
}
func (c *connection) dispatch(raw []byte) data {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return failure(nil, -32700, "Parse error")
	}
	msg, err := fields(raw, "jsonrpc", "method", "params", "id")
	method := text(msg["method"])
	if err != nil || text(msg["jsonrpc"]) != "2.0" || method == "" {
		return failure(nil, -32600, "Invalid Request")
	}
	if msg["id"] == nil {
		if method == "notifications/initialized" && c.initialized {
			if _, err := params(msg["params"]); err == nil {
				c.ready = true
			}
		}
		return nil
	}
	id, ok := requestID(msg["id"])
	if !ok {
		return failure(nil, -32600, "Invalid Request")
	}
	bad := func() data { return failure(id, -32602, "Invalid params") }
	p := msg["params"]
	var result data
	switch method {
	case "initialize":
		o, err := params(p, "protocolVersion", "capabilities", "clientInfo")
		version := text(o["protocolVersion"])
		if err != nil || c.initialized || version == "" || len(o["capabilities"]) == 0 || o["capabilities"][0] != '{' || len(o["clientInfo"]) == 0 || o["clientInfo"][0] != '{' {
			return bad()
		}
		if !slices.Contains(versions, version) {
			version = versions[0]
		}
		result = data{"protocolVersion": version, "serverInfo": data{"name": "hl-brief", "version": "1.0.0"}, "capabilities": data{"tools": data{"listChanged": false}}}
		c.initialized = true
	case "ping":
		if _, err := params(p); err != nil {
			return bad()
		}
		result = data{}
	case "tools/list", "tools/call":
		if !c.ready {
			return failure(id, -32002, "Not initialized")
		}
		if method == "tools/list" {
			if _, err := params(p); err != nil {
				return bad()
			}
			tool := data{
				"name": toolName, "description": "Read one offline household export. Traffic covers only observed hourly buckets.",
				"inputSchema": data{"type": "object", "properties": data{}, "additionalProperties": false},
				"annotations": data{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false},
			}
			result = data{"tools": []data{tool}}
		} else {
			o, err := params(p, "name", "arguments")
			if err != nil || text(o["name"]) != toolName {
				return bad()
			}
			if args := o["arguments"]; args != nil {
				if _, err := fields(args); err != nil {
					return bad()
				}
			}
			b, err := json.Marshal(c.summary)
			if err != nil {
				return failure(id, -32603, "Internal error")
			}
			result = data{"content": []data{{"type": "text", "text": string(b)}}}
		}
	default:
		return failure(id, -32601, "Method not found")
	}
	return data{"jsonrpc": "2.0", "id": id, "result": result}
}

// Serve consumes the supplied export once, before handling newline-framed MCP.
// Oversized frames close the session without echoing untrusted bytes.
func Serve(export, in io.Reader, out io.Writer) error {
	s, err := load(export)
	if err != nil {
		return invalid
	}
	c := connection{summary: s}
	scan := bufio.NewScanner(in)
	scan.Buffer(make([]byte, 4096), 16<<10)
	enc := json.NewEncoder(out)
	for scan.Scan() {
		raw := bytes.TrimSpace(scan.Bytes())
		if len(raw) == 0 {
			continue
		}
		if resp := c.dispatch(raw); resp != nil {
			if err := enc.Encode(resp); err != nil {
				return err
			}
		}
	}
	return scan.Err()
}
