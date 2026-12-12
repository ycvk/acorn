package wire

import (
	"context"
	"time"

	"github.com/ycvk/acorn/internal/config"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/settings"
	oakstore "github.com/ycvk/acorn/internal/oak/store"
)

func ReindexMemory(ctx context.Context, cfg *config.Config) (domain.MemoryIndex, error) {
	if err := cfg.ValidateExecutionReady(); err != nil {
		return domain.MemoryIndex{}, err
	}
	db, err := oakstore.Open(cfg.Runtime.StorageDir, oakstore.OpenOptions{Exclusive: true})
	if err != nil {
		return domain.MemoryIndex{}, err
	}
	defer db.Close()
	owner, err := settings.NewService(db, db, time.Now)
	if err != nil {
		return domain.MemoryIndex{}, err
	}
	engine, err := buildMemory(ctx, cfg, db, owner, time.Now, true)
	if err != nil {
		return domain.MemoryIndex{}, err
	}
	if err := engine.Reindex(ctx); err != nil {
		return domain.MemoryIndex{}, err
	}
	return db.MemoryIndex(ctx)
}
