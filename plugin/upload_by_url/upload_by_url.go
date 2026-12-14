package upload_by_url

import (
	"bytes"
	"io"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"time"

	"github.com/Brawl345/gobot/logger"
	"github.com/Brawl345/gobot/plugin"
	"github.com/Brawl345/gobot/utils"
	"github.com/Brawl345/gobot/utils/httpUtils"
	"github.com/Brawl345/gobot/utils/tgUtils"
	"github.com/PaulSonOfLars/gotgbot/v2"
	"slices"
)

const uploadTimeout = 3 * time.Minute

var (
	log      = logger.New("upload_by_url")
	audioExt = []string{"mp3", "ogg", "ogv", "flac", "wav"}
	imageExt = []string{"jpg", "jpeg", "png"}
	videoExt = []string{"mp4", "avi"}
)

type Plugin struct{}

func New() *Plugin {
	return &Plugin{}
}

func (p *Plugin) Name() string {
	return "upload_by_url"
}

func (p *Plugin) Commands() []gotgbot.BotCommand {
	return nil
}

func (p *Plugin) Handlers(*gotgbot.User) []plugin.Handler {
	return []plugin.Handler{
		&plugin.CommandHandler{
			Trigger:     regexp.MustCompile(`(https?://.+\.(zip|7z|rar|tar\.(?:gz|bzip2)|jpe?g|png|gif|apk|avi|wav|mp[34]|og[gv]))`),
			HandlerFunc: onFileLink,
		},
	}
}

func onFileLink(b *gotgbot.Bot, c plugin.GobotContext) error {
	url := c.Matches[1]
	ext := c.Matches[2]

	if err := httpUtils.IsPrivateURL(url); err != nil {
		log.Warn().
			Str("url", url).
			Err(err).
			Msg("Blocked SSRF attempt")
		return nil
	}

	req, err := http.NewRequest("HEAD", url, nil)
	if err != nil {
		log.Err(err).
			Str("url", url).
			Msg("Failed to create request")
		return nil
	}
	req.Header.Set("User-Agent", utils.UserAgent)
	client := &http.Client{
		Transport:     httpUtils.SSRFSafeClient.Transport,
		Timeout:       5 * time.Second,
		CheckRedirect: httpUtils.SSRFSafeClient.CheckRedirect,
	}
	resp, err := client.Do(req)
	if err != nil {
		log.Err(err).
			Str("url", url).
			Msg("Failed to send request")
		return nil
	}
	_ = resp.Body.Close()

	contentLength := resp.Header.Get("Content-Length")
	if contentLength == "" {
		log.Debug().
			Str("url", url).
			Msg("Content-Length header is empty")
		return nil
	}

	fileSize, err := strconv.ParseInt(contentLength, 10, 64)
	if err != nil {
		log.Err(err).
			Str("url", url).
			Str("contentLength", contentLength).
			Msg("Failed to parse content length")
		return nil
	}
	if fileSize > tgUtils.MaxFilesizeUpload {
		log.Error().
			Str("url", url).
			Int64("fileSize", fileSize).
			Msg("File is too big")
		return nil
	}

	if fileSize == 0 {
		log.Error().
			Str("url", url).
			Msg("File is empty")
		return nil
	}

	if slices.Contains(imageExt, ext) && fileSize < tgUtils.MaxPhotosizeThroughTelegram {
		return nil
	}

	// Send file through Telegram first
	if fileSize < tgUtils.MaxFilesizeDownload {
		if slices.Contains(audioExt, ext) {
			_, err = c.EffectiveMessage.ReplyAudio(b, gotgbot.InputFileByURL(url), nil)
		} else if slices.Contains(videoExt, ext) {
			_, err = c.EffectiveMessage.ReplyVideo(b, gotgbot.InputFileByURL(url),
				&gotgbot.SendVideoOpts{SupportsStreaming: true},
			)
		} else if slices.Contains(imageExt, ext) && fileSize < tgUtils.MaxPhotosizeUpload {
			_, err = c.EffectiveMessage.ReplyPhoto(b, gotgbot.InputFileByURL(url), nil)
		} else {
			_, err = c.EffectiveMessage.ReplyDocument(b, gotgbot.InputFileByURL(url), nil)
		}
		if err == nil {
			return nil
		}
		log.Warn().
			Err(err).
			Str("url", url).
			Msg("Failed to send file through Telegram")
	}

	resp, err = httpUtils.SSRFSafeClient.Get(url)
	if err != nil {
		log.Err(err).
			Str("url", url).
			Msg("Failed to get file")
		return nil
	}

	defer func(Body io.ReadCloser) {
		err := Body.Close()
		if err != nil {
			log.Err(err).
				Str("url", url).
				Msg("Failed to close response body")
		}
	}(resp.Body)

	fileName := path.Base(url)
	body := io.LimitReader(resp.Body, tgUtils.MaxFilesizeUpload)
	upload := &gotgbot.RequestOpts{Timeout: uploadTimeout}

	if slices.Contains(audioExt, ext) {
		_, err = c.EffectiveMessage.ReplyAudio(b, gotgbot.InputFileByReader(fileName, body), &gotgbot.SendAudioOpts{RequestOpts: upload})
	} else if slices.Contains(videoExt, ext) {
		_, err = c.EffectiveMessage.ReplyVideo(b, gotgbot.InputFileByReader(fileName, body),
			&gotgbot.SendVideoOpts{SupportsStreaming: true, RequestOpts: upload},
		)
	} else if slices.Contains(imageExt, ext) && fileSize < tgUtils.MaxPhotosizeUpload {
		var data []byte
		data, err = io.ReadAll(body)
		if err == nil {
			_, err = c.EffectiveMessage.ReplyPhoto(b, gotgbot.InputFileByReader(fileName, bytes.NewReader(data)), &gotgbot.SendPhotoOpts{RequestOpts: upload})
			if err != nil {
				_, err = c.EffectiveMessage.ReplyDocument(b, gotgbot.InputFileByReader(fileName, bytes.NewReader(data)), &gotgbot.SendDocumentOpts{RequestOpts: upload})
			}
		}
	} else {
		_, err = c.EffectiveMessage.ReplyDocument(b, gotgbot.InputFileByReader(fileName, body), &gotgbot.SendDocumentOpts{RequestOpts: upload})
	}
	if err != nil {
		log.Err(err).
			Str("url", url).
			Msg("Failed to send file manually")
	}
	return nil
}
