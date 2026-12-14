package sql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/Brawl345/gobot/logger"
	"github.com/Brawl345/gobot/model"
	"github.com/jmoiron/sqlx"
)

type (
	googleImagesService struct {
		*sqlx.DB
		log *logger.Logger
	}

	Image struct {
		QueryID    int64  `db:"query_id"`
		ImageURL   string `db:"image_url"`
		ContextURL string `db:"context_url"`
		GIF        bool   `db:"is_gif"`
	}
)

func (i Image) ImageLink() string {
	return i.ImageURL
}

func (i Image) ContextLink() string {
	return i.ContextURL
}

func (i Image) IsGIF() bool {
	return i.GIF
}

func NewGoogleImagesService(db *sqlx.DB) *googleImagesService {
	return &googleImagesService{
		DB:  db,
		log: logger.New("googleImagesService"),
	}
}

func (db *googleImagesService) GetImages(query string) (model.ImageSearchImages, error) {
	query = strings.ToLower(query)
	const selectQuery = `SELECT query_id, image_url, context_url, is_gif, current_index
		FROM google_images gi
		JOIN google_images_queries giq ON giq.id = gi.query_id
		WHERE giq.id = (SELECT MAX(id) FROM google_images_queries WHERE query = ?)
		ORDER BY gi.id`

	rows, err := db.Queryx(selectQuery, query)
	if err != nil {
		return model.ImageSearchImages{}, err
	}
	defer func(rows *sqlx.Rows) {
		err := rows.Close()
		if err != nil {
			db.log.Err(err).Send()
		}
	}(rows)

	var images []model.ImageSearchImage
	var currentIndex int
	var queryID int64
	for rows.Next() {
		var image Image
		err := rows.Scan(&queryID, &image.ImageURL, &image.ContextURL, &image.GIF, &currentIndex)
		if err != nil {
			db.log.Err(err).Send()
			return model.ImageSearchImages{}, err
		}
		images = append(images, image)
	}

	return model.ImageSearchImages{
		CurrentIndex: currentIndex,
		QueryID:      queryID,
		Images:       images,
	}, nil
}

func (db *googleImagesService) GetImagesFromQueryID(queryID int64) (model.ImageSearchImages, error) {
	const selectQuery = `SELECT image_url, context_url, is_gif, current_index
		FROM google_images gi
		JOIN google_images_queries giq ON giq.id = gi.query_id
		WHERE query_id = ?
		ORDER BY gi.id`

	rows, err := db.Queryx(selectQuery, queryID)
	if err != nil {
		return model.ImageSearchImages{}, err
	}
	defer func(rows *sqlx.Rows) {
		err := rows.Close()
		if err != nil {
			db.log.Err(err).Send()
		}
	}(rows)

	var images []model.ImageSearchImage
	var currentIndex int
	for rows.Next() {
		var image Image
		err := rows.Scan(&image.ImageURL, &image.ContextURL, &image.GIF, &currentIndex)
		if err != nil {
			db.log.Err(err).Send()
			return model.ImageSearchImages{}, err
		}
		images = append(images, image)
	}

	return model.ImageSearchImages{
		CurrentIndex: currentIndex,
		QueryID:      queryID,
		Images:       images,
	}, nil

}

func (db *googleImagesService) SaveImages(query string, wrapper *model.ImageSearchImages) (int64, error) {
	query = strings.ToLower(query)
	tx, err := db.BeginTxx(context.Background(), nil)
	if err != nil {
		return 0, err
	}

	defer func(tx *sqlx.Tx) {
		err := tx.Rollback()
		if err != nil && !errors.Is(err, sql.ErrTxDone) {
			db.log.Err(err).Msg("failed to rollback transaction")
		}
	}(tx)

	const insertSearchQuery = `INSERT INTO google_images_queries (query, current_index) VALUES (?, ?)`
	res, err := tx.Exec(insertSearchQuery, query, wrapper.CurrentIndex)
	if err != nil {
		return 0, err
	}

	lastInsertID, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}

	if len(wrapper.Images) > 0 {
		valueStrings := make([]string, 0, len(wrapper.Images))
		valueArgs := make([]any, 0, len(wrapper.Images)*4)
		for _, image := range wrapper.Images {
			valueStrings = append(valueStrings, "(?, ?, ?, ?)")
			valueArgs = append(valueArgs, lastInsertID, image.ImageLink(), image.ContextLink(), image.IsGIF())
		}
		insertImages := fmt.Sprintf("INSERT INTO google_images (query_id, image_url, context_url, is_gif) VALUES %s",
			strings.Join(valueStrings, ","))
		_, err = tx.Exec(insertImages, valueArgs...)
		if err != nil {
			return 0, err
		}
	}

	if err = tx.Commit(); err != nil {
		return 0, err
	}

	return lastInsertID, nil
}

func (db *googleImagesService) SaveIndex(queryID int64, index int) error {
	const updateQuery = `UPDATE google_images_queries SET current_index = ? WHERE id = ?`
	_, err := db.Exec(updateQuery, index, queryID)
	return err
}
