package wikipedia

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/Brawl345/gobot/logger"
	"github.com/Brawl345/gobot/plugin"
	"github.com/Brawl345/gobot/utils"
	"github.com/Brawl345/gobot/utils/httpUtils"
	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/rs/xid"
)

var log = logger.New("wikipedia")

const (
	maxNumDisambiguationList = 5
	userAgent                = "Gobot/1.0 (Telegram Bot; +https://github.com/Brawl345/gobot)"
)

type Plugin struct{}

func New() *Plugin {
	return &Plugin{}
}

func (p *Plugin) Name() string {
	return "wikipedia"
}

func (p *Plugin) Commands() []gotgbot.BotCommand {
	return []gotgbot.BotCommand{
		{
			Command:     "wiki",
			Description: "<Begriff> - In der Wikipedia nachschlagen",
		},
		{
			Command:     "wiki_en",
			Description: "<Begriff> - In der englischen Wikipedia nachschlagen",
		},
	}
}

func (p *Plugin) Handlers(botInfo *gotgbot.User) []plugin.Handler {
	return []plugin.Handler{
		&plugin.CommandHandler{
			Trigger:     regexp.MustCompile(fmt.Sprintf(`(?i)^/wiki(?:@%s)? (?P<query>.+)$`, botInfo.Username)),
			HandlerFunc: onArticle,
		},
		&plugin.CommandHandler{
			Trigger:     regexp.MustCompile(fmt.Sprintf(`(?i)^/wiki_(?P<lang>\w+)(?:@%s)? (?P<query>.+)$`, botInfo.Username)),
			HandlerFunc: onArticle,
		},
		&plugin.CommandHandler{
			Trigger:     regexp.MustCompile(`(?i)https?://(?P<lang>\w+).(?:m.)?wikipedia.org/wiki/(?P<query>[^\s#]+)(?:#(?P<section>\S+))?`),
			HandlerFunc: onArticle,
		},
	}
}

func fetchArticle(lang, titles string, exintro, explaintext bool) (*Response, error) {
	requestUrl := url.URL{
		Scheme: "https",
		Host:   fmt.Sprintf("%s.wikipedia.org", lang),
		Path:   "/w/api.php",
	}

	q := requestUrl.Query()
	q.Set("action", "query")
	q.Set("titles", titles)
	q.Set("format", "json")
	q.Set("prop", "info|pageprops|extracts")
	q.Set("redirects", "1")
	q.Set("formatversion", "2")
	q.Set("inprop", "url")
	q.Set("ppprop", "disambiguation")
	if exintro {
		q.Set("exintro", "1")
	}
	if explaintext {
		q.Set("explaintext", "1")
	}

	requestUrl.RawQuery = q.Encode()

	var response Response
	err := httpUtils.MakeRequest(httpUtils.RequestOptions{
		Method:   httpUtils.MethodGet,
		URL:      requestUrl.String(),
		Headers:  map[string]string{"User-Agent": userAgent},
		Response: &response,
	})
	if err != nil {
		return nil, err
	}

	return &response, nil
}

func extractIntro(text string) string {
	if loc := regexHeading.FindStringIndex(text); loc != nil {
		return text[:loc[0]]
	}
	return text
}

func extractSection(text, section string) (title, body string, ok bool) {
	headings := regexHeading.FindAllStringSubmatchIndex(text, -1)
	for i, h := range headings {
		title = strings.TrimSpace(text[h[4]:h[5]])
		if !strings.EqualFold(title, section) {
			continue
		}

		level := h[3] - h[2]
		end := len(text)
		for _, next := range headings[i+1:] {
			if next[3]-next[2] <= level {
				end = next[0]
				break
			}
		}

		body = regexHeading.ReplaceAllString(text[h[1]:end], "")
		body = strings.TrimSpace(regexBlankLines.ReplaceAllString(body, "\n"))
		return title, body, body != ""
	}
	return "", "", false
}

func onArticle(b *gotgbot.Bot, c plugin.GobotContext) error {
	query := c.NamedMatches["query"]
	lang := c.NamedMatches["lang"]
	if lang == "" {
		lang = "de"
	}
	section := c.NamedMatches["section"]

	query = strings.NewReplacer(
		"_", " ",
		"?", "\\?",
	).Replace(query)
	query = regexWprov.ReplaceAllString(query, "")
	query, err := url.PathUnescape(query)
	if err != nil {
		guid := xid.New().String()
		log.Err(err).
			Str("guid", guid).
			Str("query", query).
			Msg("Failed to unescape query")
		_, err = c.EffectiveMessage.ReplyMessage(b, fmt.Sprintf("❌ Es ist ein Fehler aufgetreten.%s", utils.EmbedGUID(guid)),
			utils.DefaultSendOptions())
		return err
	}

	response, err := fetchArticle(lang, query, section == "", true)
	if err != nil {
		if _, ok := errors.AsType[*net.DNSError](err); ok {
			_, err := c.EffectiveMessage.ReplyMessage(b, "❌ Diese Wikipedia-Sprachversion existiert nicht.", nil)
			return err
		}

		guid := xid.New().String()
		log.Err(err).
			Str("guid", guid).
			Str("query", query).
			Msg("Failed to get Wikipedia response")
		_, err = c.EffectiveMessage.ReplyMessage(b, fmt.Sprintf("❌ Es ist ein Fehler aufgetreten.%s", utils.EmbedGUID(guid)),
			utils.DefaultSendOptions())
		return err
	}

	if len(response.Query.Pages) == 0 {
		_, err := c.EffectiveMessage.ReplyMessage(b, "❌ Artikel nicht gefunden.", utils.DefaultSendOptions())
		return err
	}

	article := response.Query.Pages[0]
	if article.Missing {
		_, err := c.EffectiveMessage.ReplyMessage(b, "❌ Artikel nicht gefunden.", utils.DefaultSendOptions())
		return err
	}

	if article.Invalid {
		log.Error().
			Str("query", query).
			Str("invalid_reason", article.InvalidReason).
			Msg("Invalid article")
		_, err := c.EffectiveMessage.ReplyMessage(b, "❌ Artikel nicht gefunden.", utils.DefaultSendOptions())
		return err
	}

	var sb strings.Builder

	sb.WriteString(
		fmt.Sprintf(
			"<b><a href=\"%s\">%s</a></b>\n",
			utils.Escape(article.URL),
			utils.Escape(article.Title),
		),
	)

	if article.Pageprops.Disambiguation {
		// Need to parse the disambiguation page manually
		disambResponse, err := fetchArticle(lang, article.Title, false, false)
		if err != nil {
			guid := xid.New().String()
			log.Err(err).
				Str("guid", guid).
				Str("query", query).
				Msg("Failed to get disambiugation response")
			_, err = c.EffectiveMessage.ReplyMessage(b, fmt.Sprintf("❌ Es ist ein Fehler aufgetreten.%s", utils.EmbedGUID(guid)),
				utils.DefaultSendOptions())
			return err
		}

		matches := regexDisambiguation.FindAllStringSubmatch(disambResponse.Query.Pages[0].Text, -1)
		sb.WriteString("<i>Dies ist eine Begriffsklärungsseite.</i>\n")
		if len(matches) > 0 {
			sb.WriteString("\n<b>Meintest du:</b>\n")
			for i, match := range matches {
				if i == maxNumDisambiguationList {
					break
				}
				articleTitle := strings.TrimSpace(match[1])
				articleTitle = regexHTML.ReplaceAllString(articleTitle, "")
				sb.WriteString(fmt.Sprintf("* %s\n", utils.Escape(articleTitle)))
			}
		}

		_, err = c.EffectiveMessage.ReplyMessage(b, sb.String(), &gotgbot.SendMessageOpts{
			ReplyParameters:     &gotgbot.ReplyParameters{AllowSendingWithoutReply: true},
			LinkPreviewOptions:  &gotgbot.LinkPreviewOptions{IsDisabled: true},
			DisableNotification: true,
			ParseMode:           gotgbot.ParseModeHTML,
			ReplyMarkup: &gotgbot.InlineKeyboardMarkup{
				InlineKeyboard: [][]gotgbot.InlineKeyboardButton{
					{
						{
							Text:  "...weitere?",
							Url:   article.URL,
							Style: gotgbot.KeyboardButtonStylePrimary,
						},
					},
				},
			},
		})
		return err
	}

	if section != "" {
		section = strings.ReplaceAll(section, "_", " ")
		section, err = url.PathUnescape(section)
		if err != nil {
			guid := xid.New().String()
			log.Err(err).
				Str("guid", guid).
				Str("query", query).
				Str("section", section).
				Msg("Failed to unescape section")
			_, err = c.EffectiveMessage.ReplyMessage(b, fmt.Sprintf("❌ Es ist ein Fehler aufgetreten.%s", utils.EmbedGUID(guid)),
				utils.DefaultSendOptions())
			return err
		}
		if sectionTitle, sectionText, ok := extractSection(article.Text, section); ok {
			sb.WriteString(
				fmt.Sprintf(
					"<b>Abschnitt:</b> <i>%s</i>\n",
					utils.Escape(sectionTitle),
				),
			)
			article.Text = sectionText
		} else {
			article.Text = extractIntro(article.Text)
		}
	}

	summary := strings.TrimSpace(article.Text)
	summary = utils.TruncateText(summary, 400, "...")
	sb.WriteString(
		fmt.Sprintf(
			"%s\n",
			utils.Escape(summary),
		),
	)

	_, err = c.EffectiveMessage.ReplyMessage(b, sb.String(), utils.DefaultSendOptions())
	return err
}
