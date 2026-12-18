package backup

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	nameLayout    = "familybot-2006-01-02-150405.db"
	nightlyHour   = 3
	checkInterval = 10 * time.Minute
)

type Snapshotter interface {
	SnapshotTo(ctx context.Context, path string) error
}

type Backuper struct {
	db   Snapshotter
	dir  string
	keep int
	loc  *time.Location
	log  *slog.Logger
}

func New(db Snapshotter, dir string, keep int, loc *time.Location, log *slog.Logger) *Backuper {
	return &Backuper{db: db, dir: dir, keep: keep, loc: loc, log: log}
}

// Run makes a backup whenever the latest one predates the most recent nightly
// cutoff, so a machine that was asleep or off at night catches up when it wakes.
func (b *Backuper) Run(ctx context.Context) {
	t := time.NewTicker(checkInterval)
	defer t.Stop()
	for {
		if err := b.Tick(ctx, time.Now().In(b.loc)); err != nil {
			b.log.Error("backup", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (b *Backuper) Tick(ctx context.Context, now time.Time) error {
	backups, err := b.list()
	if err != nil {
		return err
	}
	if len(backups) > 0 && !backups[len(backups)-1].at.Before(lastCutoff(now)) {
		return nil
	}
	path, err := b.Now(ctx, now)
	if err != nil {
		return err
	}
	b.log.Info("backup written", "path", path)
	return nil
}

func (b *Backuper) Now(ctx context.Context, now time.Time) (string, error) {
	if err := os.MkdirAll(b.dir, 0o700); err != nil {
		return "", err
	}
	name := now.In(b.loc).Format(nameLayout)
	final := filepath.Join(b.dir, name)
	partial := filepath.Join(b.dir, "."+name+".partial")
	os.Remove(partial)
	if err := b.db.SnapshotTo(ctx, partial); err != nil {
		os.Remove(partial)
		return "", fmt.Errorf("snapshot: %w", err)
	}
	if err := os.Rename(partial, final); err != nil {
		os.Remove(partial)
		return "", err
	}
	if err := b.prune(); err != nil {
		return final, fmt.Errorf("prune: %w", err)
	}
	return final, nil
}

func lastCutoff(now time.Time) time.Time {
	cutoff := time.Date(now.Year(), now.Month(), now.Day(), nightlyHour, 0, 0, 0, now.Location())
	if now.Before(cutoff) {
		cutoff = cutoff.AddDate(0, 0, -1)
	}
	return cutoff
}

type file struct {
	path string
	at   time.Time
}

// list returns backups oldest first. iCloud replaces files it offloads with
// ".<name>.icloud" placeholders; those still count as backups.
func (b *Backuper) list() ([]file, error) {
	entries, err := os.ReadDir(b.dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var files []file
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") && strings.HasSuffix(name, ".icloud") {
			name = strings.TrimSuffix(strings.TrimPrefix(name, "."), ".icloud")
		}
		at, err := time.ParseInLocation(nameLayout, name, b.loc)
		if err != nil {
			continue
		}
		files = append(files, file{path: filepath.Join(b.dir, e.Name()), at: at})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].at.Before(files[j].at) })
	return files, nil
}

func (b *Backuper) prune() error {
	files, err := b.list()
	if err != nil {
		return err
	}
	for len(files) > b.keep {
		if err := os.Remove(files[0].path); err != nil {
			return err
		}
		files = files[1:]
	}
	return nil
}
