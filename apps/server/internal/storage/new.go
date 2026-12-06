package storage

import (
	"github.com/hankeybannister/linkvault/apps/server/internal/config"
)

// New returns the storage cfg describes: the S3 bucket when SPACES_* are
// set, else the local folder, the choice packages/filesystem makes.
func New(cfg config.StorageConfig) (Storage, error) {
	if cfg.S3 == nil {
		return Local{Root: cfg.Dir}, nil
	}
	s, err := newS3(*cfg.S3)
	if err != nil {
		return nil, err
	}
	return s, nil
}
