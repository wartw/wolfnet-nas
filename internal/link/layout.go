package link

// Layout says how the disks of a Linux computer are divided. It is part of
// every backup of a whole computer, and a restore builds the disks from it.
type Layout struct {
	Boot   string       `json:"boot"` // uefi, bios
	Arch   string       `json:"arch"`
	Disks  []LayoutDisk `json:"disks"`
	Groups []LayoutVG   `json:"groups"`
	FS     []LayoutFS   `json:"fs"`
}

type LayoutDisk struct {
	Name   string       `json:"name"` // /dev/sda
	Size   int64        `json:"size"`
	Sector int64        `json:"sector"`
	Table  string       `json:"table"` // gpt, dos
	ID     string       `json:"id"`
	Parts  []LayoutPart `json:"parts"`
}

type LayoutPart struct {
	Num    int    `json:"num"`
	Path   string `json:"path"`  // /dev/sda1
	Start  int64  `json:"start"` // sectors
	Size   int64  `json:"size"`
	Type   string `json:"type"`
	UUID   string `json:"uuid"`
	Name   string `json:"name"`
	Attrs  string `json:"attrs"`
	Active bool   `json:"active"`
}

// LayoutVG is an LVM volume group with plain volumes.
type LayoutVG struct {
	Name   string     `json:"name"`
	PVs    []string   `json:"pvs"` // paths of partitions
	Extent int64      `json:"extent"`
	LVs    []LayoutLV `json:"lvs"`
}

type LayoutLV struct {
	Name string `json:"name"`
	Path string `json:"path"` // /dev/mapper/vg-lv
	Size int64  `json:"size"`
}

type LayoutFS struct {
	Dev   string `json:"dev"` // path of a partition or volume
	Type  string `json:"type"`
	UUID  string `json:"uuid"`
	Label string `json:"label"`
	Mount string `json:"mount"` // "" for swap
	Sub   string `json:"sub"`   // btrfs subvolume
	Size  int64  `json:"size"`
	Used  int64  `json:"used"`
}

// LayoutFile is where the agent keeps it, inside the backup too.
const LayoutFile = "/var/lib/nas-agent/layout.json"
