package image_search

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/Brawl345/gobot/logger"
	"github.com/PaulSonOfLars/gotgbot/v2"

	"github.com/Brawl345/gobot/model"
	"github.com/Brawl345/gobot/plugin"
	"github.com/Brawl345/gobot/utils"
	"github.com/Brawl345/gobot/utils/httpUtils"
	"github.com/Brawl345/gobot/utils/tgUtils"
	"github.com/rs/xid"
)

const maxImages = 15

var (
	log        = logger.New("image_search")
	httpClient = httpUtils.NewHTTPClientWithTimeout(30 * time.Second)
)

type (
	Plugin struct {
		credentialService  model.CredentialService
		imageSearchService Service
	}

	CleanupService interface {
		Cleanup() error
	}

	Service interface {
		GetImages(query string) (model.ImageSearchImages, error)
		GetImagesFromQueryID(queryID int64) (model.ImageSearchImages, error)
		SaveImages(query string, wrapper *model.ImageSearchImages) (int64, error)
		SaveIndex(queryID int64, index int) error
	}
)

func New(credentialService model.CredentialService, imageSearchService Service, cleanupService CleanupService) *Plugin {
	time.AfterFunc(24*time.Hour, func() {
		cleanup(cleanupService)
	})

	return &Plugin{
		credentialService:  credentialService,
		imageSearchService: imageSearchService,
	}
}

func cleanup(cleanupService CleanupService) {
	log.Debug().Msg("starting cleanup")
	defer time.AfterFunc(24*time.Hour, func() {
		cleanup(cleanupService)
	})

	err := cleanupService.Cleanup()
	if err != nil {
		log.Error().Err(err).Msg("error cleaning up image search")
	}

}

func (p *Plugin) Name() string {
	return "image_search"
}

func (p *Plugin) Commands() []gotgbot.BotCommand {
	return []gotgbot.BotCommand{
		{
			Command:     "i",
			Description: "<Suchbegriff> - Nach Bildern suchen",
		},
	}
}

func (p *Plugin) Handlers(botInfo *gotgbot.User) []plugin.Handler {
	return []plugin.Handler{
		&plugin.CommandHandler{
			Trigger:     regexp.MustCompile(fmt.Sprintf(`(?i)^/i(?:@%s)? (.+)$`, botInfo.Username)),
			HandlerFunc: p.onImageSearch,
		},
		&plugin.CallbackHandler{
			Trigger:      regexp.MustCompile(`^i:(\d+)$`),
			HandlerFunc:  p.onImageSearchCallback,
			DeleteButton: true,
			Cooldown:     5 * time.Second,
		},
	}
}

func (p *Plugin) doImageSearch(b *gotgbot.Bot, c *plugin.GobotContext) error {
	apiKey := p.credentialService.GetKey("serpapi_api_key")
	if apiKey == "" {
		log.Warn().Msg("serpapi_api_key not found")
		_, err := c.EffectiveMessage.ReplyMessage(b,
			"❌ <code>serpapi_api_key</code> fehlt.",
			utils.DefaultSendOptions(),
		)
		return err
	}

	query := c.Matches[1]
	tgUtils.SendActionAsync(b, c.EffectiveChat, gotgbot.ChatActionUploadPhoto)

	var wrapper model.ImageSearchImages
	var err error
	if c.CallbackQuery != nil {
		queryID, err := strconv.ParseInt(query, 10, 64)
		if err != nil {
			return err
		}

		wrapper, err = p.imageSearchService.GetImagesFromQueryID(queryID)
		if err != nil {
			return err
		}
		if len(wrapper.Images) == 0 {
			return ErrNoImagesFound
		}
	} else {
		wrapper, err = p.imageSearchService.GetImages(query)
	}
	if err != nil {
		return fmt.Errorf("error getting images from db: %w", err)
	}

	if len(wrapper.Images) == 0 {
		requestUrl := url.URL{
			Scheme: "https",
			Host:   "serpapi.com",
			Path:   "/search.json",
		}

		q := requestUrl.Query()
		q.Set("api_key", apiKey)
		q.Set("engine", "google_images_light")
		q.Set("q", query)
		q.Set("hl", "de")
		q.Set("gl", "de")
		q.Set("safe", "active")

		requestUrl.RawQuery = q.Encode()

		var response Response
		var errorResponse Response
		err = httpUtils.MakeRequest(httpUtils.RequestOptions{
			Method:        httpUtils.MethodGet,
			URL:           requestUrl.String(),
			Client:        httpClient,
			Response:      &response,
			ErrorResponse: &errorResponse,
		})

		if err != nil {
			if errorResponse.Error != "" {
				return fmt.Errorf("error getting images: %w: %s", err, errorResponse.Error)
			}
			return fmt.Errorf("error getting images: %w", err)
		}

		items := make([]model.ImageSearchImage, 0, maxImages)
		for _, image := range response.ImagesResults {
			if image.Original == "" {
				continue
			}
			items = append(items, image)
			if len(items) == maxImages {
				break
			}
		}

		if len(items) == 0 {
			if response.Error != "" {
				log.Debug().Str("error", response.Error).Msg("no images returned")
			}
			return ErrNoImagesFound
		}

		wrapper.Images = items
		queryID, err := p.imageSearchService.SaveImages(query, &model.ImageSearchImages{
			Images: wrapper.Images,
		})
		if err != nil {
			return fmt.Errorf("error saving images: %w", err)
		}
		wrapper.QueryID = queryID
	}

	index := wrapper.CurrentIndex
	if index < 0 || index >= len(wrapper.Images) {
		index = 0
	}
	var success bool
	var numberOfTries int
	var maxNumberOfTries = len(wrapper.Images)

	for !success && numberOfTries < maxNumberOfTries {
		image := wrapper.Images[index]
		caption := fmt.Sprintf(
			"<a href=\"%s\">🖼 Vollbild</a> • <a href=\"%s\">🌐 Seite aufrufen</a>",
			utils.Escape(image.ImageLink()),
			utils.Escape(image.ContextLink()),
		)
		replyMarkup := &gotgbot.InlineKeyboardMarkup{
			InlineKeyboard: [][]gotgbot.InlineKeyboardButton{
				{
					{
						Text:         "Nächstes Bild",
						CallbackData: fmt.Sprintf("i:%d", wrapper.QueryID),
					},
				},
			},
		}

		if image.IsGIF() {
			_, err = c.EffectiveMessage.ReplyDocument(b, gotgbot.InputFileByURL(image.ImageLink()), &gotgbot.SendDocumentOpts{
				Caption: caption,
				ReplyParameters: &gotgbot.ReplyParameters{
					AllowSendingWithoutReply: true,
				},
				DisableNotification: true,
				ParseMode:           gotgbot.ParseModeHTML,
				ReplyMarkup:         replyMarkup,
			})
		} else {
			_, err = c.EffectiveMessage.ReplyPhoto(b, gotgbot.InputFileByURL(image.ImageLink()), &gotgbot.SendPhotoOpts{
				Caption: caption,
				ReplyParameters: &gotgbot.ReplyParameters{
					AllowSendingWithoutReply: true,
				},
				DisableNotification: true,
				ParseMode:           gotgbot.ParseModeHTML,
				ReplyMarkup:         replyMarkup,
			})
		}

		index++
		if index >= len(wrapper.Images) {
			index = 0
		}

		if err == nil {
			success = true
		} else {
			if !tgUtils.IsBadRequest(err) {
				return fmt.Errorf("error sending image: %w", err)
			}
			numberOfTries++
			log.Err(err).
				Interface("image", image).
				Msg("error sending image")
		}
	}

	if success {
		err = p.imageSearchService.SaveIndex(wrapper.QueryID, index)
		if err != nil {
			log.Err(err).
				Msg("error saving to db")
		}
		return nil
	} else {
		return ErrCouldNotDownloadAnyImage
	}
}

func (p *Plugin) onImageSearch(b *gotgbot.Bot, c plugin.GobotContext) error {
	err := p.doImageSearch(b, &c)
	if err != nil {
		if errors.Is(err, ErrNoImagesFound) {
			_, err = c.EffectiveMessage.ReplyMessage(b, "❌ Keine Bilder gefunden.", utils.DefaultSendOptions())
		} else if errors.Is(err, ErrCouldNotDownloadAnyImage) {
			_, err = c.EffectiveMessage.ReplyMessage(b, "❌ Es konnte kein Bild heruntergeladen werden.", utils.DefaultSendOptions())
		} else if httpError, ok := errors.AsType[*httpUtils.HttpError](err); ok && httpError.StatusCode == http.StatusTooManyRequests {
			_, err = c.EffectiveMessage.ReplyMessage(b, "❌ Rate-Limit erreicht. Bitte versuche es morgen erneut.", utils.DefaultSendOptions())
		} else {
			guid := xid.New().String()
			log.Err(err).
				Str("guid", guid).
				Msg("error doing image search")
			_, err = c.EffectiveMessage.ReplyMessage(b, fmt.Sprintf("❌ Es ist ein Fehler aufgetreten.%s", utils.EmbedGUID(guid)), utils.DefaultSendOptions())
		}
		return err
	}
	return nil
}

func (p *Plugin) onImageSearchCallback(b *gotgbot.Bot, c plugin.GobotContext) error {
	// ignore callback queries older than 7 days
	callbackTime := utils.TimestampToTime(c.CallbackQuery.Message.GetDate())
	if callbackTime.Add(utils.Week).Before(time.Now()) {
		_, err := c.CallbackQuery.Answer(b, &gotgbot.AnswerCallbackQueryOpts{
			Text:      "❌ Bitte sende den Befehl erneut ab.",
			ShowAlert: true,
		})
		return err
	}

	_, _ = c.CallbackQuery.Answer(b, &gotgbot.AnswerCallbackQueryOpts{
		Text:      "Nächstes Bild wird gesendet...",
		ShowAlert: false,
	})
	err := p.doImageSearch(b, &c)
	if err != nil {
		log.Err(err).
			Str("query_id", c.Matches[1]).
			Msg("error doing image search")
	}
	return nil
}
