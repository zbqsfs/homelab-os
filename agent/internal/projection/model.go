// Package projection parses remote read-only views. It cannot send requests,
// run commands, or access the filesystem. Unknown upstream fields are never
// forwarded to the console.
package projection

type View struct {
	Devices    []Device    `json:"devices"`
	Nodes      []Node      `json:"nodes"`
	Edges      []Edge      `json:"edges"`
	APs        []AP        `json:"aps"`
	Services   []Service   `json:"services"`
	Containers []Container `json:"containers"`
	Volumes    []Volume    `json:"volumes"`
	Rooms      []Room      `json:"rooms"`
	Bluetooth  []Bluetooth `json:"bluetooth"`
	Proxy      Proxy       `json:"proxy"`
}

type Device struct {
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	MAC              string          `json:"mac,omitempty"`
	Addresses        []string        `json:"addresses"`
	Sources          []string        `json:"sources"`
	Groups           []string        `json:"groups"`
	Plan             string          `json:"plan,omitempty"`
	Fixed            *bool           `json:"fixed,omitempty"`
	Conflict         bool            `json:"conflict,omitempty"`
	Status           string          `json:"status"`
	APID             string          `json:"apId,omitempty"`
	AP               string          `json:"ap,omitempty"`
	Band             string          `json:"band,omitempty"`
	RSSI             *int            `json:"rssi,omitempty"`
	SSID             string          `json:"ssid,omitempty"`
	ConnectedSeconds *int64          `json:"connectedSeconds,omitempty"`
	HAAvailable      *int            `json:"haAvailable,omitempty"`
	HATotal          *int            `json:"haTotal,omitempty"`
	LastSeen         int64           `json:"lastSeen,omitempty"`
	LeaseUntil       int64           `json:"leaseUntil,omitempty"`
	AddressHistory   []AddressRecord `json:"addressHistory,omitempty"`
}

type AddressRecord struct {
	present    bool
	published  bool
	ambiguous  bool
	IP         string   `json:"ip"`
	Plan       string   `json:"plan,omitempty"`
	Label      string   `json:"label,omitempty"`
	Fixed      *bool    `json:"fixed,omitempty"`
	Historical bool     `json:"historical,omitempty"`
	Conflict   bool     `json:"conflict,omitempty"`
	Since      int64    `json:"since,omitempty"`
	LeaseUntil int64    `json:"leaseUntil,omitempty"`
	Sources    []string `json:"sources"`
}

type Node struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Status      string   `json:"status"`
	ParentID    string   `json:"parentId,omitempty"`
	IP          string   `json:"ip,omitempty"`
	Model       string   `json:"model,omitempty"`
	CPU         *float64 `json:"cpu,omitempty"`
	MemoryUsed  *uint64  `json:"memoryUsed,omitempty"`
	MemoryTotal *uint64  `json:"memoryTotal,omitempty"`
	SpeedMbps   *uint64  `json:"speedMbps,omitempty"`
}
type Edge struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Kind   string `json:"kind"`
	Source string `json:"source"`
	Basis  string `json:"basis"`
}
type AP struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	MAC     string  `json:"mac,omitempty"`
	Model   string  `json:"model,omitempty"`
	IP      string  `json:"ip,omitempty"`
	Status  string  `json:"status"`
	Clients *int    `json:"clients,omitempty"`
	Radios  []Radio `json:"radios"`
}
type Radio struct {
	Band     string   `json:"band"`
	Channel  *int     `json:"channel,omitempty"`
	WidthMHz *int     `json:"widthMHz,omitempty"`
	PowerDBm *int     `json:"powerDbm,omitempty"`
	SSIDs    []string `json:"ssids"`
}
type Service struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Group        string   `json:"group,omitempty"`
	Status       string   `json:"status"`
	URL          string   `json:"url,omitempty"`
	HostID       string   `json:"hostId,omitempty"`
	ContainerIDs []string `json:"containerIds"`
	CheckedAt    int64    `json:"checkedAt,omitempty"`
}
type Container struct {
	ID      string   `json:"id"`
	HostID  string   `json:"hostId"`
	Name    string   `json:"name"`
	Project string   `json:"project,omitempty"`
	Service string   `json:"service,omitempty"`
	Status  string   `json:"status"`
	Health  string   `json:"health,omitempty"`
	Network string   `json:"network,omitempty"`
	IP      string   `json:"ip,omitempty"`
	Ports   []string `json:"ports"`
	Standby bool     `json:"standby,omitempty"`
}
type Volume struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	HostID string  `json:"hostId"`
	Kind   string  `json:"kind"`
	Total  *uint64 `json:"total,omitempty"`
	Used   *uint64 `json:"used,omitempty"`
	Status string  `json:"status"`
}
type Room struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Presence  *bool    `json:"presence,omitempty"`
	Lux       *float64 `json:"lux,omitempty"`
	Status    string   `json:"status"`
	UpdatedAt int64    `json:"updatedAt,omitempty"`
}
type Bluetooth struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	RoomID  string `json:"roomId,omitempty"`
	Battery *int   `json:"battery,omitempty"`
	MAC     string `json:"mac,omitempty"`
	Source  string `json:"source,omitempty"`
	Status  string `json:"status"`
}
type Proxy struct {
	Version       string       `json:"version,omitempty"`
	Mode          string       `json:"mode,omitempty"`
	Groups        []Group      `json:"groups"`
	Connections   []Connection `json:"connections"`
	UploadTotal   *uint64      `json:"uploadTotal,omitempty"`
	DownloadTotal *uint64      `json:"downloadTotal,omitempty"`
}
type Group struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Selected string   `json:"selected,omitempty"`
	Chain    []string `json:"chain"`
	Options  []string `json:"options"`
	Status   string   `json:"status"`
	DelayMS  *int     `json:"delayMs,omitempty"`
}
type Connection struct {
	ID         string   `json:"id"`
	SourceIP   string   `json:"sourceIp,omitempty"`
	Network    string   `json:"network,omitempty"`
	Chain      []string `json:"chain"`
	Upload     uint64   `json:"upload"`
	Download   uint64   `json:"download"`
	Kind       string   `json:"kind"`
	DeviceID   string   `json:"deviceId,omitempty"`
	OwnerBasis string   `json:"ownerBasis,omitempty"`
	start      int64
}
