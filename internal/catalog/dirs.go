package catalog

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"

	"github.com/csdeTR/tinymr/internal/store"
)

var (
	ErrDirNotEmpty    = errors.New("directory is not empty")
	ErrDirCycle       = errors.New("directory move creates a cycle")
	ErrNotFound       = errors.New("not found")
	ErrExists         = errors.New("name already exists")
	ErrTrackInUse     = errors.New("track is referenced")
	ErrSystemDir      = errors.New("system directory cannot be renamed or deleted")
	ErrParentRequired = errors.New("parent directory is required")
	ErrParentInvalid  = errors.New("parent directory does not exist")
)

type Dir struct {
	ID       int64  `json:"id"`
	ParentID *int64 `json:"parentId"`
	Name     string `json:"name"`
	Path     string `json:"path"`
	System   bool   `json:"system"`
}

type Catalog struct {
	store *store.Store
}

func New(st *store.Store) *Catalog {
	return &Catalog{store: st}
}

func (c *Catalog) ListDirs(ctx context.Context) ([]Dir, error) {
	rows, err := c.store.DB.QueryContext(ctx, `SELECT id, parent_id, name, system FROM dirs ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var dirs []Dir
	for rows.Next() {
		var dir Dir
		var parent sql.NullInt64
		var system int
		if err := rows.Scan(&dir.ID, &parent, &dir.Name, &system); err != nil {
			return nil, err
		}
		dir.System = system != 0
		if parent.Valid {
			id := parent.Int64
			dir.ParentID = &id
		}
		dirs = append(dirs, dir)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	assignPaths(dirs)
	return dirs, nil
}

func assignPaths(dirs []Dir) {
	byID := make(map[int64]*Dir, len(dirs))
	for i := range dirs {
		byID[dirs[i].ID] = &dirs[i]
	}
	var build func(*Dir) string
	build = func(dir *Dir) string {
		if dir.Path != "" {
			return dir.Path
		}
		name := dir.Name
		if dir.ParentID != nil {
			if parent, ok := byID[*dir.ParentID]; ok {
				name = build(parent) + "/" + name
			}
		}
		dir.Path = name
		return dir.Path
	}
	for i := range dirs {
		build(&dirs[i])
	}
}

func (c *Catalog) Dir(ctx context.Context, id int64) (Dir, error) {
	dirs, err := c.ListDirs(ctx)
	if err != nil {
		return Dir{}, err
	}
	for _, dir := range dirs {
		if dir.ID == id {
			return dir, nil
		}
	}
	return Dir{}, ErrNotFound
}

func (c *Catalog) CreateDir(ctx context.Context, parentID *int64, name string) (Dir, error) {
	name, err := validateDirName(name)
	if err != nil {
		return Dir{}, err
	}
	if parentID != nil {
		var exists int
		if err := c.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM dirs WHERE id = ?`, *parentID).Scan(&exists); err != nil {
			return Dir{}, err
		}
		if exists == 0 {
			return Dir{}, ErrNotFound
		}
	}
	res, err := c.store.DB.ExecContext(ctx, `INSERT INTO dirs (parent_id, name) VALUES (?, ?)`, parentID, name)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return Dir{}, ErrExists
		}
		return Dir{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Dir{}, err
	}
	return c.Dir(ctx, id)
}

func (c *Catalog) CreateChildDir(ctx context.Context, parentID *int64, name string) (Dir, error) {
	if parentID == nil || *parentID <= 0 {
		return Dir{}, ErrParentRequired
	}
	name, err := validateDirName(name)
	if err != nil {
		return Dir{}, err
	}
	var exists int
	if err := c.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM dirs WHERE id = ?`, *parentID).Scan(&exists); err != nil {
		return Dir{}, err
	}
	if exists == 0 {
		return Dir{}, ErrParentInvalid
	}
	res, err := c.store.DB.ExecContext(ctx, `INSERT INTO dirs (parent_id, name) VALUES (?, ?)`, parentID, name)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return Dir{}, ErrExists
		}
		return Dir{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Dir{}, err
	}
	return c.Dir(ctx, id)
}

func (c *Catalog) UpdateDir(ctx context.Context, id int64, name string, parentID *int64) (Dir, error) {
	dir, err := c.Dir(ctx, id)
	if err != nil {
		return Dir{}, err
	}
	if dir.System && strings.TrimSpace(name) != dir.Name {
		return Dir{}, ErrSystemDir
	}
	name, err = validateDirName(name)
	if err != nil {
		return Dir{}, err
	}
	if parentID != nil {
		if *parentID == id {
			return Dir{}, ErrDirCycle
		}
		descendants, err := c.descendants(ctx, id)
		if err != nil {
			return Dir{}, err
		}
		if descendants[*parentID] {
			return Dir{}, ErrDirCycle
		}
	}
	_, err = c.store.DB.ExecContext(ctx, `UPDATE dirs SET parent_id = ?, name = ? WHERE id = ?`, parentID, name, id)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return Dir{}, ErrExists
		}
		return Dir{}, err
	}
	return c.Dir(ctx, id)
}

func (c *Catalog) descendants(ctx context.Context, id int64) (map[int64]bool, error) {
	dirs, err := c.ListDirs(ctx)
	if err != nil {
		return nil, err
	}
	children := make(map[int64][]int64)
	for _, dir := range dirs {
		if dir.ParentID != nil {
			children[*dir.ParentID] = append(children[*dir.ParentID], dir.ID)
		}
	}
	out := make(map[int64]bool)
	stack := append([]int64(nil), children[id]...)
	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if out[current] {
			continue
		}
		out[current] = true
		stack = append(stack, children[current]...)
	}
	return out, nil
}

func (c *Catalog) DeleteDir(ctx context.Context, id int64) error {
	dir, err := c.Dir(ctx, id)
	if err != nil {
		return err
	}
	if dir.System {
		return ErrSystemDir
	}
	var childDirs, tracks int
	if err := c.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM dirs WHERE parent_id = ?`, id).Scan(&childDirs); err != nil {
		return err
	}
	if err := c.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM tracks WHERE dir_id = ?`, id).Scan(&tracks); err != nil {
		return err
	}
	if childDirs > 0 || tracks > 0 {
		return ErrDirNotEmpty
	}
	res, err := c.store.DB.ExecContext(ctx, `DELETE FROM dirs WHERE id = ?`, id)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (c *Catalog) DefaultDirID(ctx context.Context) (int64, error) {
	var id int64
	err := c.store.DB.QueryRowContext(ctx, `SELECT id FROM dirs WHERE parent_id IS NULL ORDER BY CASE WHEN name = 'default' THEN 0 ELSE 1 END, id LIMIT 1`).Scan(&id)
	if err == nil {
		_, _ = c.store.DB.ExecContext(ctx, `UPDATE dirs SET system = 1 WHERE id = ?`, id)
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	dir, err := c.CreateDir(ctx, nil, "default")
	if err != nil {
		return 0, err
	}
	_, _ = c.store.DB.ExecContext(ctx, `UPDATE dirs SET system = 1 WHERE id = ?`, dir.ID)
	return dir.ID, nil
}

func validateDirName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 128 {
		return "", errors.New("directory name must be 1 to 128 characters")
	}
	if name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		return "", errors.New("directory name cannot contain slashes")
	}
	return name, nil
}

func sortedIDs(ids map[int64]bool) []int64 {
	out := make([]int64, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
