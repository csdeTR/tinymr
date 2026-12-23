package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/csdeTR/tinymr/internal/apptime"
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

type Favicon struct {
	Icon64  string `json:"icon64,omitempty"`
	Icon128 string `json:"icon128,omitempty"`
	Icon300 string `json:"icon300,omitempty"`
}

type Appearance struct {
	Mode    string  `json:"mode"`
	Font    Font    `json:"font"`
	Favicon Favicon `json:"favicon"`
	Artwork string  `json:"artwork,omitempty"`
	Dark    Theme   `json:"dark"`
	Light   Theme   `json:"light"`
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
	Storage  bool `json:"storage"`
}

type OriginalsColumns struct {
	Version   int  `json:"version"`
	FileName  bool `json:"fileName"`
	Artist    bool `json:"artist"`
	Album     bool `json:"album"`
	Size      bool `json:"size"`
	Directory bool `json:"directory"`
	AddedAt   bool `json:"addedAt"`
}

type LowMemorySettings struct {
	SequentialImport   bool `json:"sequentialImport"`
	WeakPasswordHash   bool `json:"weakPasswordHash"`
	LimitGoMemory      bool `json:"limitGoMemory"`
	FFmpegSingleThread bool `json:"ffmpegSingleThread"`
	SerialUploads      bool `json:"serialUploads"`
	CompactSQLite      bool `json:"compactSqlite"`
}

type Settings struct {
	Brand                     string            `json:"brand"`
	PageInfo                  string            `json:"pageInfo"`
	Language                  string            `json:"language"`
	Timezone                  string            `json:"timezone"`
	Bitrate                   int               `json:"bitrate"`
	CacheSeconds              int               `json:"cacheSeconds"`
	CacheExtended             bool              `json:"cacheExtended"`
	CacheMode                 string            `json:"cacheMode"`
	PlayPasswordOn            bool              `json:"playPasswordOn"`
	AutoShuffle               bool              `json:"autoShuffle"`
	ShuffleResetOnQueueChange bool              `json:"shuffleResetOnQueueChange"`
	ShuffleAfter              int               `json:"shuffleAfter"`
	KeepOriginal              bool              `json:"keepOriginal"`
	KeepOriginalStorage       string            `json:"keepOriginalStorage"`
	DisplayOrder              string            `json:"displayOrder"`
	LibraryColumns            LibraryColumns    `json:"libraryColumns"`
	OriginalsColumns          OriginalsColumns  `json:"originalsColumns"`
	Motion                    bool              `json:"motion"`
	ShowAdmin                 bool              `json:"showAdmin"`
	IdleWakePx                int               `json:"idleWakePx"`
	SidebarWidth              int               `json:"sidebarWidth"`
	Dock                      Dock              `json:"dock"`
	Appearance                Appearance        `json:"appearance"`
	LowMemory                 LowMemorySettings `json:"lowMemory"`
	Storages                  []Storage         `json:"storages"`

	// 旧页面仍会发送资料库列设置，解码后直接丢弃，避免升级后保存设置报错。
	LegacyLibraryDisplay json.RawMessage `json:"libraryDisplay,omitempty"`
}

func Default() Settings {
	return Settings{
		Brand:                     "Tiny MusicRadio",
		PageInfo:                  defaultPageInfo,
		Language:                  "zh-CN",
		Timezone:                  "UTC",
		Bitrate:                   128,
		CacheSeconds:              180,
		CacheMode:                 "deferred",
		PlayPasswordOn:            false,
		AutoShuffle:               true,
		ShuffleResetOnQueueChange: true,
		ShuffleAfter:              0,
		KeepOriginal:              false,
		KeepOriginalStorage:       "local",
		DisplayOrder:              "stacked",
		LibraryColumns:            LibraryColumns{Version: 3, Artist: true, Album: true, Bitrate: true, Duration: true},
		OriginalsColumns:          OriginalsColumns{Version: 1, FileName: true, Artist: true, Album: true, Size: true, AddedAt: true},
		Motion:                    true,
		ShowAdmin:                 true,
		IdleWakePx:                500,
		SidebarWidth:              224,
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

func (s Settings) EffectiveLowMemory(low bool) LowMemorySettings {
	if low {
		return LowMemorySettings{
			SequentialImport:   true,
			WeakPasswordHash:   true,
			LimitGoMemory:      true,
			FFmpegSingleThread: true,
			SerialUploads:      true,
			CompactSQLite:      true,
		}
	}
	return s.LowMemory
}

func (s Settings) Effective(low bool) Settings {
	next := s
	next.LowMemory = s.EffectiveLowMemory(low)
	return next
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

const defaultPageInfoEN = `# Tiny MusicRadio

A continuously playing private radio station.

## How to listen
- Click the center button to start playback, and click again to stop.
- Each time playback starts, the track and position are chosen at random.
- The position cannot be dragged, and you cannot skip to the next track.

## Two playback modes
- Live stream: about 8 seconds behind, matching the play position in the admin page.
- Cache stream: prefetches upcoming content for smoother playback on unstable networks.
`

func DefaultForLanguage(lang string) Settings {
	s := Default()
	if lang == "en" {
		s.Language = "en"
		s.PageInfo = defaultPageInfoEN
	}
	return s
}

func supportedLanguage(lang string) bool {
	return lang == "zh-CN" || lang == "en"
}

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
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin settings transaction: %w", err)
	}
	defer tx.Rollback()
	if err := SaveTx(ctx, tx, s); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit settings: %w", err)
	}
	return nil
}

func SaveTx(ctx context.Context, tx *sql.Tx, s Settings) error {
	s.normalize()
	if err := s.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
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
	if !supportedLanguage(s.Language) {
		s.Language = "zh-CN"
	}
	if s.Timezone == "" {
		s.Timezone = "UTC"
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
	} else {
		if s.LibraryColumns.Version == 1 {
			s.LibraryColumns.Version = 2
			s.LibraryColumns.Storage = false
		}
		if s.LibraryColumns.Version == 2 {
			s.LibraryColumns.Version = 3
			s.LibraryColumns.AddedAt = false
		}
	}
	if s.OriginalsColumns.Version == 0 {
		s.OriginalsColumns = Default().OriginalsColumns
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
		} else {
			s.Storages[i].Builtin = false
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
	if !supportedLanguage(s.Language) {
		return errors.New("unsupported language")
	}
	if !apptime.Valid(s.Timezone) {
		return errors.New("unsupported timezone")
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
	if s.ShuffleAfter < 0 || s.ShuffleAfter > 9999 {
		return errors.New("shuffle_after must be between 0 and 9999")
	}
	if s.LibraryColumns.Version != 3 {
		return errors.New("invalid library_columns version")
	}
	if s.OriginalsColumns.Version != 1 {
		return errors.New("invalid originals_columns version")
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
	font := s.Appearance.Font
	if !oneOf(font.Source, "", "url", "local", "system") {
		return errors.New("invalid font source")
	}
	if font.URL != "" && !validCSSURL(font.URL, false) {
		return errors.New("invalid font url")
	}
	if font.DataURL != "" && !strings.HasPrefix(font.DataURL, "data:font/") && !strings.HasPrefix(font.DataURL, "data:application/font") {
		return errors.New("invalid font data")
	}
	if font.Family != "" && !validFontFamily(font.Family) {
		return errors.New("invalid font family")
	}
	for name, color := range map[string]string{
		"dark accent": s.Appearance.Dark.Accent, "light accent": s.Appearance.Light.Accent,
	} {
		if color != "" && !validHexColor(color) {
			return fmt.Errorf("invalid %s color", name)
		}
	}
	for name, raw := range map[string]string{
		"dark play background": s.Appearance.Dark.PlayBg, "light play background": s.Appearance.Light.PlayBg,
		"dark admin background": s.Appearance.Dark.AdminBg, "light admin background": s.Appearance.Light.AdminBg,
	} {
		if raw != "" && !validCSSURL(raw, true) {
			return fmt.Errorf("invalid %s", name)
		}
	}
	for _, icon := range []string{s.Appearance.Favicon.Icon64, s.Appearance.Favicon.Icon128, s.Appearance.Favicon.Icon300} {
		if icon != "" && !strings.HasPrefix(icon, "/media/icon/") {
			return errors.New("invalid favicon url")
		}
	}
	if art := s.Appearance.Artwork; art != "" && !strings.HasPrefix(art, "/media/artwork/") {
		return errors.New("invalid artwork url")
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
		if st.ID == "local" {
			if st.Type != "local" {
				return errors.New("local storage type is required")
			}
			localFound = true
		} else {
			switch st.Type {
			case "s3":
				if strings.TrimSpace(st.Endpoint) == "" || strings.TrimSpace(st.Bucket) == "" {
					return fmt.Errorf("storage %q requires endpoint and bucket", st.ID)
				}
			case "webdav":
				if strings.TrimSpace(st.URL) == "" {
					return fmt.Errorf("storage %q requires url", st.ID)
				}
			default:
				return fmt.Errorf("invalid storage type %q", st.Type)
			}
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

func validCSSURL(raw string, imageOnly bool) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return true
	}
	if strings.ContainsAny(raw, "\r\n\t\\\"'{}<>") {
		return false
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "javascript:") || strings.HasPrefix(lower, "vbscript:") {
		return false
	}
	if strings.HasPrefix(lower, "data:") {
		if imageOnly {
			return strings.HasPrefix(lower, "data:image/")
		}
		return strings.HasPrefix(lower, "data:font/") || strings.HasPrefix(lower, "data:application/font")
	}
	if strings.ContainsAny(raw, "();") {
		return false
	}
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

func validFontFamily(family string) bool {
	if len(family) > 128 {
		return false
	}
	if strings.ContainsAny(family, "\r\n\t\\\"'(){};<>") {
		return false
	}
	lower := strings.ToLower(family)
	return !strings.Contains(lower, "javascript:") && !strings.Contains(lower, "expression(")
}

func validHexColor(value string) bool {
	if len(value) != 4 && len(value) != 5 && len(value) != 7 && len(value) != 9 {
		return false
	}
	if value[0] != '#' {
		return false
	}
	for _, r := range value[1:] {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

func validStorageID(id string) bool {
	if id == "" || len(id) > 24 || id[0] < 'a' || id[0] > 'z' {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}

func StorageWarnings(st Storage) []string {
	var out []string
	switch st.Type {
	case "webdav":
		u, err := url.Parse(strings.TrimSpace(st.URL))
		if err == nil && strings.EqualFold(u.Scheme, "http") && (st.Username != "" || st.Password != "") {
			out = append(out, "WebDAV 使用 HTTP 且携带账号密码，凭据将以明文传输。")
		}
	case "s3":
		endpoint := strings.ToLower(strings.TrimSpace(st.Endpoint))
		if strings.HasPrefix(endpoint, "http://") && (st.AccessKey != "" || st.SecretKey != "") {
			out = append(out, "S3 端点使用 HTTP 且携带访问密钥，凭据将以明文传输。")
		}
	}
	return out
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
	delete(out, "lowMemory")
	return out
}
