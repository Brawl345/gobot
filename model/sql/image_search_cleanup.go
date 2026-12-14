package sql

import (
	"github.com/Brawl345/gobot/logger"
	"github.com/jmoiron/sqlx"
)

type imageSearchCleanupService struct {
	*sqlx.DB
	log *logger.Logger
}

func NewImageSearchCleanupService(db *sqlx.DB) *imageSearchCleanupService {
	return &imageSearchCleanupService{
		DB:  db,
		log: logger.New("imageSearchCleanupService"),
	}
}

func (db *imageSearchCleanupService) Cleanup() error {
	const query = `DELETE FROM image_search_queries WHERE created_at < NOW() - INTERVAL 7 DAY`
	_, err := db.Exec(query)
	return err
}
