package expand

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"slices"

	"github.com/Brawl345/gobot/logger"
	"github.com/Brawl345/gobot/plugin"
	"github.com/Brawl345/gobot/utils"
	"github.com/Brawl345/gobot/utils/httpUtils"
	tgUtils "github.com/Brawl345/gobot/utils/tgUtils"
	"github.com/PaulSonOfLars/gotgbot/v2"
)

var log = logger.New("expand")

const (
	MaxDepth           = 7
	MaxLinksPerMessage = 3
)

type Plugin struct{}

func New() *Plugin {
	return &Plugin{}
}

func (p *Plugin) Name() string {
	return "expand"
}

func (p *Plugin) Commands() []gotgbot.BotCommand {
	return []gotgbot.BotCommand{
		{
			Command:     "expand",
			Description: "<URL> - Link entkürzen",
		},
	}
}

func (p *Plugin) Handlers(botInfo *gotgbot.User) []plugin.Handler {
	return []plugin.Handler{
		&plugin.CommandHandler{
			Trigger:     regexp.MustCompile(fmt.Sprintf(`(?i)^/expand(?:@%s)? .+$`, botInfo.Username)),
			HandlerFunc: onExpand,
		},
		&plugin.CommandHandler{
			Trigger:     regexp.MustCompile(fmt.Sprintf(`(?i)^/expand(?:@%s)?$`, botInfo.Username)),
			HandlerFunc: onExpandFromReply,
		},
		&plugin.CommandHandler{
			Trigger:     regexp.MustCompile(`(?i)(?:bit\.ly|bitly\.com|j\.mp|tinyurl.com)/.+`),
			HandlerFunc: onExpand,
		},
	}
}

func expandUrl(url string) (string, error) {
	if err := httpUtils.IsPrivateURL(url); err != nil {
		return "", fmt.Errorf("blocked private URL: %w", err)
	}

	req, err := http.NewRequest("HEAD", url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", utils.UserAgent)
	client := &http.Client{
		Transport: httpUtils.SSRFSafeClient.Transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Timeout: 10 * time.Second,
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}

	if resp.Header.Get("Location") == "" {
		return "", &httpUtils.HttpError{
			StatusCode: resp.StatusCode,
		}
	}

	return resp.Header.Get("Location"), nil
}

func loop(sb *strings.Builder, url string, depth int) {
	expandedUrl, err := expandUrl(url)
	if err != nil {
		if httpErr, ok := errors.AsType[*httpUtils.HttpError](err); ok {
			sb.WriteString(fmt.Sprintf("➡ <b>HTTP-Status %d %s</b>\n", httpErr.StatusCode, httpErr.StatusText()))
			return
		}
		sb.WriteString("❌ <b>Nicht erreichbar</b>\n")
		log.Err(err).
			Str("url", url).
			Msg("Error expanding url")
		return
	}
	sb.WriteString(fmt.Sprintf("➡ %s\n", utils.Escape(expandedUrl)))
	if depth >= MaxDepth {
		sb.WriteString("➡ ...\n")
		return
	}

	loop(sb, expandedUrl, depth+1)
}

func onExpand(b *gotgbot.Bot, c plugin.GobotContext) error {
	tgUtils.SendActionAsync(b, c.EffectiveChat, gotgbot.ChatActionTyping)

	var shortUrls []string

	for _, entity := range tgUtils.ParseAnyEntityTypes(c.EffectiveMessage, []tgUtils.EntityType{tgUtils.EntityTypeURL, tgUtils.EntityTextLink}) {
		if !slices.Contains(shortUrls, entity.Url) {
			shortUrls = append(shortUrls, entity.Url)
		}
	}

	if len(shortUrls) == 0 {
		_, err := c.EffectiveMessage.ReplyMessage(b, "Keine Links gefunden", utils.DefaultSendOptions())
		return err
	}

	var limitExceeded bool
	if len(shortUrls) > MaxLinksPerMessage {
		shortUrls = shortUrls[:MaxLinksPerMessage]
		limitExceeded = true
	}

	var sb strings.Builder

	for _, url := range shortUrls {
		if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
			url = fmt.Sprintf("http://%s", url)
		}
		sb.WriteString(fmt.Sprintf("%s\n", utils.Escape(url)))
		loop(&sb, url, 1)
		sb.WriteString("\n")
	}

	if limitExceeded {
		sb.WriteString("💡 <i>...weitere Links ignoriert</i>\n")
	}

	_, err := c.EffectiveMessage.ReplyMessage(b, sb.String(), utils.DefaultSendOptions())
	return err
}

func onExpandFromReply(b *gotgbot.Bot, c plugin.GobotContext) error {
	if !tgUtils.IsReply(c.EffectiveMessage) {
		log.Debug().
			Int64("chat_id", c.EffectiveChat.Id).
			Int64("user_id", c.EffectiveUser.Id).
			Msg("Message is not a reply")
		return nil
	}

	if strings.HasPrefix(c.EffectiveMessage.ReplyToMessage.Text, "/expand") ||
		strings.HasPrefix(c.EffectiveMessage.ReplyToMessage.Caption, "/expand") {
		_, err := c.EffectiveMessage.ReplyMessage(b, "😠", utils.DefaultSendOptions())
		return err
	}

	var shortUrls []string

	for _, entity := range tgUtils.ParseAnyEntityTypes(c.EffectiveMessage.ReplyToMessage, []tgUtils.EntityType{tgUtils.EntityTypeURL, tgUtils.EntityTextLink}) {
		if !slices.Contains(shortUrls, entity.Url) {
			shortUrls = append(shortUrls, entity.Url)
		}
	}

	if len(shortUrls) == 0 {
		_, err := c.EffectiveMessage.ReplyToMessage.ReplyMessage(b, "Keine Links gefunden", utils.DefaultSendOptions())
		return err
	}

	var limitExceeded bool
	if len(shortUrls) > MaxLinksPerMessage {
		shortUrls = shortUrls[:MaxLinksPerMessage]
		limitExceeded = true
	}

	tgUtils.SendActionAsync(b, c.EffectiveChat, gotgbot.ChatActionTyping)
	var sb strings.Builder

	for _, url := range shortUrls {
		sb.WriteString(fmt.Sprintf("%s\n", utils.Escape(url)))
		loop(&sb, url, 1)
		sb.WriteString("\n")
	}

	if limitExceeded {
		sb.WriteString("💡 <i>...weitere Links ignoriert</i>\n")
	}

	_, err := c.EffectiveMessage.ReplyToMessage.ReplyMessage(b, sb.String(), utils.DefaultSendOptions())
	return err
}
