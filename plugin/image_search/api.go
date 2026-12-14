package image_search

import (
	"errors"
	"net/url"
	"path"
	"strings"
)

var (
	ErrNoImagesFound            = errors.New("no images found")
	ErrCouldNotDownloadAnyImage = errors.New("could not download any image")
)

type (
	Response struct {
		Error         string  `json:"error"`
		ImagesResults []Image `json:"images_results"`
	}

	Image struct {
		Original string `json:"original"`
		Link     string `json:"link"`
	}
)

func (i Image) ImageLink() string {
	return i.Original
}

func (i Image) ContextLink() string {
	return i.Link
}

func (i Image) IsGIF() bool {
	u, err := url.Parse(i.Original)
	if err != nil {
		return false
	}
	return strings.EqualFold(path.Ext(u.Path), ".gif")
}
