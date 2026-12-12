package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const Key = "settings"

type DockState struct {
	BgAlpha float64 `json:"bgAlpha"`
	Alpha   float64 `json:"alpha"`
	Scale   float64 `json:"scale"`
	OffsetY int     `json:"offsetY,omitempty"`
}

type Dock struct {
	AlwaysActive bool      `json:"alwaysActive"`
	Active       DockState `json:"active"`
	Hidden       DockState `json:"hidden"`
}

type Font struct {
	Source   string `json:"source"`
	URL      string `json:"url"`
	Family   string `json:"family"`
	DataURL  string `json:"dataUrl,omitempty"`
	FileName string `json:"fileName,omitempty"`
}

type Theme struct {
	Accent  string `json:"accent"`
	PlayBg  string `json:"playBg"`
	AdminBg string `json:"adminBg"`
}

type Appearance struct {
	Mode  string `json:"mode"`
	Font  Font   `json:"font"`
	Dark  Theme  `json:"dark"`
	Light Theme  `json:"light"`
}

type Storage struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Builtin   bool   `json:"builtin,omitempty"`
	Endpoint  string `json:"endpoint,omitempty"`
	Bucket    string `json:"bucket,omitempty"`
	Region    string `json:"region,omitempty"`
	AccessKey string `json:"accessKey,omitempty"`
	SecretKey string `json:"secretKey,omitempty"`
	URL       string `json:"url,omitempty"`
	Username  string `json:"username,omitempty"`
	Password  string `json:"password,omitempty"`
	SecretSet bool   `json:"secretSet,omitempty"`
}

type LibraryColumns struct {
	Version  int  `json:"version"`
	Artist   bool `json:"artist"`
	Album    bool `json:"album"`
	Bitrate  bool `json:"bitrate"`
	Duration bool `json:"duration"`
	AddedAt  bool `json:"addedAt"`
}

type Settings struct {
	Brand               string         `json:"brand"`
	PageInfo            string         `json:"pageInfo"`
	Language            string         `json:"language"`
	Bitrate             int            `json:"bitrate"`
	CacheSeconds        int            `json:"cacheSeconds"`
	CacheExtended       bool           `json:"cacheExtended"`
	CacheMode           string         `json:"cacheMode"`
	PlayPasswordOn      bool           `json:"playPasswordOn"`
	AutoShuffle         bool           `json:"autoShuffle"`
	KeepOriginal        bool           `json:"keepOriginal"`
	KeepOriginalStorage string         `json:"keepOriginalStorage"`
	DisplayOrder        string         `json:"displayOrder"`
	LibraryColumns      LibraryColumns `json:"libraryColumns"`
	Motion              bool           `json:"motion"`
	ShowAdmin           bool           `json:"showAdmin"`
	IdleWakePx          int            `json:"idleWakePx"`
	SidebarWidth        int            `json:"sidebarWidth"`
	Dock                Dock           `json:"dock"`
	Appearance          Appearance     `json:"appearance"`
	Storages            []Storage      `json:"storages"`

	// 旧页面仍会发送资料库列设置，解码后直接丢弃，避免升级后保存设置报错。
	LegacyLibraryDisplay json.RawMessage `json:"libraryDisplay,omitempty"`
}

func Default() Settings {
	return Settings{
		Brand:               "Tiny MusicRadio",
		PageInfo:            defaultPageInfo,
		Language:            "zh-CN",
		Bitrate:             128,
		CacheSeconds:        180,
		CacheMode:           "deferred",
		PlayPasswordOn:      false,
		AutoShuffle:         true,
		KeepOriginal:        false,
		KeepOriginalStorage: "local",
		DisplayOrder:        "stacked",
		LibraryColumns:      LibraryColumns{Version: 1, Artist: true, Album: true, Bitrate: true, Duration: true, AddedAt: true},
		Motion:              true,
		ShowAdmin:           true,
		IdleWakePx:          500,
		SidebarWidth:        224,
		Dock: Dock{
			AlwaysActive: false,
			Active:       DockState{BgAlpha: 0.72, Alpha: 1, Scale: 1},
			Hidden:       DockState{BgAlpha: 0.34, Alpha: 0.55, Scale: 0.88, OffsetY: 12},
		},
		Appearance: Appearance{
			Mode: "dark",
			Font: Font{
				Source: "url",
				URL:    "https://dist.csdetr.dpdns.org/MiSansVF.ttf",
				Family: "MiSans VF",
			},
			Dark:  Theme{Accent: "#ffb46b"},
			Light: Theme{Accent: "#b25a1f"},
		},
		Storages: []Storage{{ID: "local", Type: "local", Builtin: true}},
	}
}

const defaultPageInfo = `# Tiny MusicRadio

持续播放的私人电台。

## 收听方式
- 点击中央按钮开始播放，再次点击停止播放。
- 每次开始播放时，曲目与进度均为随机确定。
- 进度不可拖动，亦不可跳至下一首。

## 两种播放模式
- 实时流：延迟约 8 秒，与管理页播放进度一致。
- 缓存流：提前预取即将播放的内容，网络不稳定时更为顺畅。
`

func Load(ctx context.Context, db *sql.DB) (Settings, error) {
	s := Default()
	var raw string
	err := db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, Key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return Settings{}, fmt.Errorf("load settings: %w", err)
	}
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return Settings{}, fmt.Errorf("parse settings: %w", err)
	}
	// 旧数据没有 cacheExtended，超过 600 秒的窗口在升级后自动获得扩展权限。
	if s.CacheSeconds > 600 {
		s.CacheExtended = true
	}
	s.normalize()
	return s, nil
}

func Save(ctx context.Context, db *sql.DB, s Settings) error {
	s.normalize()
	if err := s.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, Key, string(raw))
	if err != nil {
		return fmt.Errorf("save settings: %w", err)
	}
	return nil
}

func Marshal(s Settings) (string, error) {
	s.normalize()
	if err := s.Validate(); err != nil {
		return "", err
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func (s *Settings) normalize() {
	if s.Brand == "" {
		s.Brand = "Tiny MusicRadio"
	}
	if s.Language == "" {
		s.Language = "zh-CN"
	}
	if s.Bitrate == 0 {
		s.Bitrate = 128
	}
	if s.CacheSeconds == 0 {
		s.CacheSeconds = 180
	}
	if s.CacheMode == "" {
		s.CacheMode = "deferred"
	}
	if s.DisplayOrder == "" {
		s.DisplayOrder = "stacked"
	}
	if s.LibraryColumns.Version == 0 {
		s.LibraryColumns = Default().LibraryColumns
	}
	if s.IdleWakePx == 0 {
		s.IdleWakePx = 500
	}
	if s.SidebarWidth == 0 {
		s.SidebarWidth = 224
	}
	s.LegacyLibraryDisplay = nil
	if s.Appearance.Mode == "" {
		s.Appearance.Mode = "dark"
	}
	localFound := false
	for i := range s.Storages {
		if s.Storages[i].ID == "local" {
			s.Storages[i].Type = "local"
			s.Storages[i].Builtin = true
			localFound = true
		}
	}
	if !localFound {
		s.Storages = append([]Storage{{ID: "local", Type: "local", Builtin: true}}, s.Storages...)
	}
	if s.KeepOriginalStorage == "" {
		s.KeepOriginalStorage = "local"
	}
	foundStorage := false
	for _, storage := range s.Storages {
		if storage.ID == s.KeepOriginalStorage {
			foundStorage = true
			break
		}
	}
	if !foundStorage {
		s.KeepOriginalStorage = "local"
	}
}

func (s Settings) Validate() error {
	if strings.TrimSpace(s.Brand) == "" || len(s.Brand) > 80 {
		return errors.New("brand must be 1 to 80 characters")
	}
	if len(s.PageInfo) > 64*1024 {
		return errors.New("page_info exceeds 64KB")
	}
	if s.Language != "zh-CN" {
		return errors.New("unsupported language")
	}
	if s.Bitrate < 64 || s.Bitrate > 320 {
		return errors.New("bitrate must be between 64 and 320")
	}
	if s.CacheSeconds < 60 || s.CacheSeconds > 3600 {
		return errors.New("cache_seconds must be between 60 and 3600")
	}
	if !s.CacheExtended && s.CacheSeconds > 600 {
		return errors.New("cache_seconds above 600 requires cache_extended")
	}
	if s.CacheMode != "deferred" && s.CacheMode != "immediate" {
		return errors.New("cache_mode must be deferred or immediate")
	}
	if !oneOf(s.DisplayOrder, "stacked", "artist-title", "title-artist", "title-only") {
		return errors.New("invalid display_order")
	}
	if s.LibraryColumns.Version != 1 {
		return errors.New("invalid library_columns version")
	}
	if s.IdleWakePx < 100 || s.IdleWakePx > 2000 {
		return errors.New("idle_wake_px must be between 100 and 2000")
	}
	if s.SidebarWidth < 180 || s.SidebarWidth > 320 {
		return errors.New("sidebar_width must be between 180 and 320")
	}
	if !oneOf(s.Appearance.Mode, "dark", "light", "system") {
		return errors.New("invalid appearance mode")
	}
	for name, st := range map[string]DockState{"active": s.Dock.Active, "hidden": s.Dock.Hidden} {
		if st.BgAlpha < 0.1 || st.BgAlpha > 0.95 || st.Alpha < 0.1 || st.Alpha > 1 {
			return fmt.Errorf("invalid dock %s opacity", name)
		}
		if st.Scale < 0.6 || st.Scale > 1.1 {
			return fmt.Errorf("invalid dock %s scale", name)
		}
	}
	if s.Dock.Hidden.OffsetY < 8 || s.Dock.Hidden.OffsetY > 24 {
		return errors.New("dock hidden offset must be between 8 and 24")
	}
	ids := make(map[string]bool, len(s.Storages))
	localFound := false
	for _, st := range s.Storages {
		if !validStorageID(st.ID) {
			return fmt.Errorf("invalid storage id %q", st.ID)
		}
		if ids[st.ID] {
			return fmt.Errorf("duplicate storage id %q", st.ID)
		}
		ids[st.ID] = true
		switch st.Type {
		case "local", "s3", "webdav":
		default:
			return fmt.Errorf("invalid storage type %q", st.Type)
		}
		if st.ID == "local" {
			localFound = true
		}
	}
	if !localFound {
		return errors.New("local storage is required")
	}
	if !ids[s.KeepOriginalStorage] {
		return errors.New("keep_original_storage does not exist")
	}
	return nil
}

func validStorageID(id string) bool {
	if id == "" || len(id) > 32 {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && r != '_' {
			return false
		}
	}
	return true
}

func oneOf(value string, values ...string) bool {
	for _, candidate := range values {
		if value == candidate {
			return true
		}
	}
	return false
}

func Public(s Settings) map[string]any {
	raw, _ := json.Marshal(s)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	delete(out, "storages")
	delete(out, "keepOriginalStorage")
	return out
}
