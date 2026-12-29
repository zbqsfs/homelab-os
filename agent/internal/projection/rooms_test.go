package projection

import (
	"homelab-agent/internal/config"
	"testing"
)

func TestExplicitRoomMapping(t *testing.T) {
	v := project(t, inputs(t))
	v.MapRooms(map[string]config.RoomMapping{"a": {RoomID: "b", RoomName: "Ambiguous"}})
	if v.Rooms[0].ID != "room:a" || v.Bluetooth[0].RoomID != "room:a" {
		t.Fatal("ambiguous mapping reused identity")
	}
	v.MapRooms(map[string]config.RoomMapping{"a": {RoomID: "desk", RoomName: "Test area", Order: 5}, "zone-b": {RoomID: "other"}})
	if v.Rooms[2].ID != "room:desk" || v.Rooms[2].Name != "Test area" || v.Bluetooth[0].RoomID != "room:desk" || v.Rooms[0].ID != "room:b" {
		t.Fatal("wrong room mapping", v.Rooms)
	}
}
