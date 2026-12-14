package gpt

import (
	"cmp"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Brawl345/gobot/logger"
	"github.com/Brawl345/gobot/model"
	"github.com/Brawl345/gobot/plugin"
	"github.com/Brawl345/gobot/utils"
	"github.com/Brawl345/gobot/utils/httpUtils"
	"github.com/Brawl345/gobot/utils/tgUtils"
	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/rs/xid"
)

const (
	MaxRetries               = 3
	MaxOutputTokens          = 8000
	MaxToolCallRounds        = 8
	ReasoningEffort          = "low"
	DefaultReasoningSummary  = "auto"
	DefaultSystemInstruction = "Du befindest dich in einer Telegram-Gruppenkonversation mit mehreren Nutzern. Nachrichten sind mit dem jeweiligen Nutzernamen vorangestellt. Antworte nur auf Deutsch. Bilder-Analyse ist AKTIVIERT."
)

var (
	log        = logger.New("gpt")
	httpClient = httpUtils.NewHTTPClientWithTimeout(60 * time.Second)
)

type (
	Plugin struct {
		credentialService model.CredentialService
		geocodingService  model.GeocodingService
		gptService        Service
		chatsMu           sync.Mutex
		chats             map[int64]*chatState
	}

	chatState struct {
		conversation sync.Mutex
		resets       uint64
	}

	Service interface {
		GetResponseID(chat *gotgbot.Chat) (model.GPTData, error)
		ResetResponseID(chat *gotgbot.Chat) error
		SetResponseID(chat *gotgbot.Chat, responseID string) error
	}
)

func New(credentialService model.CredentialService, geocodingService model.GeocodingService, gptService Service) *Plugin {
	return &Plugin{
		credentialService: credentialService,
		geocodingService:  geocodingService,
		gptService:        gptService,
		chats:             make(map[int64]*chatState),
	}
}

func (p *Plugin) stateLocked(chat *gotgbot.Chat) *chatState {
	state, ok := p.chats[chat.Id]
	if !ok {
		state = &chatState{}
		p.chats[chat.Id] = state
	}
	return state
}

func (p *Plugin) lockConversation(chat *gotgbot.Chat) (unlock func()) {
	p.chatsMu.Lock()
	state := p.stateLocked(chat)
	p.chatsMu.Unlock()
	state.conversation.Lock()
	return sync.OnceFunc(state.conversation.Unlock)
}

func (p *Plugin) resetCount(chat *gotgbot.Chat) uint64 {
	p.chatsMu.Lock()
	defer p.chatsMu.Unlock()
	return p.stateLocked(chat).resets
}

func (p *Plugin) resetConversation(chat *gotgbot.Chat) error {
	p.chatsMu.Lock()
	defer p.chatsMu.Unlock()
	p.stateLocked(chat).resets++
	return p.gptService.ResetResponseID(chat)
}

func (p *Plugin) saveResponseID(chat *gotgbot.Chat, responseID string, resetCount uint64) error {
	p.chatsMu.Lock()
	defer p.chatsMu.Unlock()
	if p.stateLocked(chat).resets != resetCount {
		return nil
	}
	return p.gptService.SetResponseID(chat, responseID)
}

func (p *Plugin) Name() string {
	return "gpt"
}

func (p *Plugin) Commands() []gotgbot.BotCommand {
	return nil
}

func (p *Plugin) Handlers(botInfo *gotgbot.User) []plugin.Handler {
	return []plugin.Handler{
		&plugin.CommandHandler{
			Trigger:     regexp.MustCompile(`(?i)^Bot, ([\s\S]+)$`),
			HandlerFunc: p.onGPT,
			GroupOnly:   true,
		},
		&plugin.CommandHandler{
			Trigger:     regexp.MustCompile(fmt.Sprintf(`(?i)^/botreset(?:@%s)?$`, botInfo.Username)),
			HandlerFunc: p.onReset,
			GroupOnly:   true,
		},
		&plugin.CommandHandler{
			Trigger:     regexp.MustCompile(fmt.Sprintf(`(?i)^/botreset(?:@%s)? ([\s\S]+)$`, botInfo.Username)),
			HandlerFunc: p.onResetAndRun,
			GroupOnly:   true,
		},
	}
}

func (p *Plugin) makeRequest(req *Request, apiKey string) (Response, error) {
	var apiResponse Response
	var apiErr APIErrorResponse
	err := httpUtils.MakeRequest(httpUtils.RequestOptions{
		Method:        httpUtils.MethodPost,
		URL:           ApiURL,
		Headers:       map[string]string{"Authorization": fmt.Sprintf("Bearer %s", apiKey)},
		Body:          req,
		Response:      &apiResponse,
		ErrorResponse: &apiErr,
		Client:        httpClient,
	})
	if err != nil {
		if apiErr.Error.Message != "" {
			log.Err(err).
				Str("api_error_type", apiErr.Error.Type).
				Str("api_error_code", apiErr.Error.Code).
				Str("api_error_message", apiErr.Error.Message).
				Msg("OpenAI API error")
		}
		return apiResponse, err
	}
	return apiResponse, nil
}

func (p *Plugin) sendWithRetry(req *Request, apiKey string) (Response, error) {
	resp, err := p.makeRequest(req, apiKey)
	for retryCount := 0; retryCount < MaxRetries; retryCount++ {
		if err == nil {
			return resp, nil
		}
		httpError, ok := errors.AsType[*httpUtils.HttpError](err)
		if !ok || !isRetryableStatus(httpError.StatusCode) {
			return resp, err
		}
		wait := time.Duration(1<<retryCount) * time.Second
		log.Warn().
			Err(err).
			Int("status_code", httpError.StatusCode).
			Int("retry_count", retryCount).
			Dur("wait", wait).
			Msg("Received server error, retrying")
		time.Sleep(wait)
		resp, err = p.makeRequest(req, apiKey)
	}
	return resp, err
}

func isRetryableStatus(statusCode int) bool {
	switch statusCode {
	case http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	}
	return false
}

func (p *Plugin) handleAPIError(b *gotgbot.Bot, c plugin.GobotContext, err error) error {
	if httpError, ok := errors.AsType[*httpUtils.HttpError](err); ok {
		if httpError.StatusCode == http.StatusBadRequest {
			guid := xid.New().String()
			log.Err(err).Str("guid", guid).Msg("HTTP 400, resetting response ID")
			if resetErr := p.resetConversation(c.EffectiveChat); resetErr != nil {
				log.Error().Err(resetErr).Int64("chat_id", c.EffectiveChat.Id).Msg("error resetting GPT data")
			}
			_, err := c.EffectiveMessage.ReplyMessage(b,
				fmt.Sprintf("❌ Es ist ein Fehler aufgetreten, Konversation wird zurückgesetzt.%s", utils.EmbedGUID(guid)),
				utils.DefaultSendOptions(),
			)
			return err
		}
		if httpError.StatusCode == http.StatusTooManyRequests {
			_, err := c.EffectiveMessage.ReplyMessage(b, "❌ Rate-Limit erreicht.", utils.DefaultSendOptions())
			return err
		}
	}
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
		_, err := c.EffectiveMessage.ReplyMessage(b, "❌ Timeout, bitte erneut versuchen.", utils.DefaultSendOptions())
		return err
	}
	guid := xid.New().String()
	log.Err(err).Str("guid", guid).Msg("Failed to send POST request")
	_, err = c.EffectiveMessage.ReplyMessage(b,
		fmt.Sprintf("❌ Es ist ein Fehler aufgetreten.%s", utils.EmbedGUID(guid)),
		utils.DefaultSendOptions(),
	)
	return err
}

func (p *Plugin) onGPT(b *gotgbot.Bot, c plugin.GobotContext) error {
	apiKey := p.credentialService.GetKey("openai_api_key")
	if apiKey == "" {
		log.Warn().Msg("openai_api_key not found")
		_, err := c.EffectiveMessage.ReplyMessage(b,
			"❌ <code>openai_api_key</code> fehlt.",
			utils.DefaultSendOptions(),
		)
		return err
	}

	systemInstruction := cmp.Or(p.credentialService.GetKey("openai_system_instruction"), DefaultSystemInstruction)
	systemInstruction += fmt.Sprintf("\n\nHeute ist %s.", utils.LocalizeDatestring(time.Now().Format("Monday, der 02.01.2006")))
	systemInstruction += "\n\n" + RichInstruction
	systemInstruction += "\n\n" + CitationInstruction
	braveKey := p.credentialService.GetKey("brave_search_api_key")
	gptModel := cmp.Or(p.credentialService.GetKey("openai_model"), DefaultModel)
	reasoning := Reasoning{
		Effort:  ReasoningEffort,
		Summary: cmp.Or(p.credentialService.GetKey("openai_reasoning_summary"), DefaultReasoningSummary),
	}
	if reasoning.Summary == "off" {
		reasoning.Summary = ""
	}

	citations := NewCitations()
	registeredTools := []Tool{
		NewWebfetchTool(c.EffectiveChat.Id, citations),
		NewCalculatorTool(),
		NewGeocodeTool(p.geocodingService, c.EffectiveChat.Id),
		NewChartTool(c.EffectiveChat.Id),
	}
	if braveKey != "" {
		registeredTools = append(registeredTools,
			NewWebsearchTool(braveKey, c.EffectiveChat.Id, citations),
			NewImagesearchTool(braveKey, c.EffectiveChat.Id),
		)
	}

	toolDefs := make([]FunctionTool, len(registeredTools))
	toolMap := make(map[string]Tool, len(registeredTools))
	for i, t := range registeredTools {
		def := t.Definition()
		toolDefs[i] = def
		toolMap[def.Name] = t
	}

	unlockConversation := p.lockConversation(c.EffectiveChat)
	defer unlockConversation()

	var previousResponseID string
	resetCount := p.resetCount(c.EffectiveChat)
	gptData, err := p.gptService.GetResponseID(c.EffectiveChat)
	if err != nil {
		log.Error().
			Err(err).
			Int64("chat_id", c.EffectiveChat.Id).
			Msg("error getting GPT data")
	}
	if gptData.ResponseID.Valid && gptData.ExpiresOn.Valid {
		if time.Now().Before(gptData.ExpiresOn.Time) {
			previousResponseID = gptData.ResponseID.String
		}
	}

	var photo *gotgbot.PhotoSize
	var inputText strings.Builder

	if tgUtils.IsReply(c.EffectiveMessage) {
		replyText, replyPhotos := replyContent(c.EffectiveMessage.ReplyToMessage)
		photo = tgUtils.GetBestResolution(replyPhotos)
		if replyText != "" {
			inputText.WriteString("-- ZUSÄTZLICHER KONTEXT --\n")
			inputText.WriteString("Dies ist zusätzlicher Kontext. Wiederhole diesen nicht wortwörtlich!\n\n")
			inputText.WriteString("Nachricht")
			if from := c.EffectiveMessage.ReplyToMessage.From; from != nil {
				inputText.WriteString(fmt.Sprintf(" von %s", from.FirstName))
				if from.LastName != "" {
					inputText.WriteString(fmt.Sprintf(" %s", from.LastName))
				}
			}
			inputText.WriteString(":\n")
			inputText.WriteString(replyText)

			if c.EffectiveMessage.Quote != nil && c.EffectiveMessage.Quote.Text != "" {
				inputText.WriteString("\n-- Beziehe dich nur auf folgenden Textteil: --\n")
				inputText.WriteString(c.EffectiveMessage.Quote.Text)
			}

			inputText.WriteString("\n-- ZUSÄTZLICHER KONTEXT ENDE --\n")
		}
	}

	if c.EffectiveMessage.ExternalReply != nil && c.EffectiveMessage.ExternalReply.Photo != nil {
		photo = tgUtils.GetBestResolution(c.EffectiveMessage.ExternalReply.Photo)
	}

	if c.EffectiveMessage.Photo != nil {
		photo = tgUtils.GetBestResolution(c.EffectiveMessage.Photo)
	}

	inputText.WriteString(fmt.Sprintf("%s: %s", c.EffectiveMessage.From.FirstName, c.Matches[1]))

	content := []any{
		InputText{Type: TypeInputText, Text: inputText.String()},
	}

	if photo != nil {
		tgUtils.SendActionAsync(b, c.EffectiveChat, gotgbot.ChatActionUploadPhoto)

		if photo.FileSize > tgUtils.MaxFilesizeDownload {
			log.Warn().Msgf("File is too big: %d", photo.FileSize)
			_, err := c.EffectiveMessage.ReplyMessage(b, "❌ Das Bild ist zu groß.", utils.DefaultSendOptions())
			return err
		}

		file, err := httpUtils.DownloadFile(b, photo.FileId)
		if err != nil {
			log.Err(err).
				Interface("photo", photo).
				Msg("Failed to get photo from Telegram")
			_, err := c.EffectiveMessage.ReplyMessage(b, "❌ Konnte Bild nicht von Telegram herunterladen.", utils.DefaultSendOptions())
			return err
		}
		defer func(file io.ReadCloser) {
			if closeErr := file.Close(); closeErr != nil {
				log.Err(closeErr).Msg("Failed to close file")
			}
		}(file)

		imageBytes, err := io.ReadAll(file)
		if err != nil {
			guid := xid.New().String()
			log.Err(err).Str("guid", guid).Msg("Failed to read image bytes")
			_, err := c.EffectiveMessage.ReplyMessage(b, fmt.Sprintf("❌ Es ist ein Fehler aufgetreten.%s", utils.EmbedGUID(guid)), utils.DefaultSendOptions())
			return err
		}

		encoded := base64.StdEncoding.EncodeToString(imageBytes)
		content = append(content, InputImage{
			Type:     TypeInputImage,
			ImageURL: fmt.Sprintf("data:image/jpeg;base64,%s", encoded),
		})
	}

	tgUtils.SendActionAsync(b, c.EffectiveChat, gotgbot.ChatActionTyping)

	req := &Request{
		Model: gptModel,
		Input: []any{
			InputMessage{Role: RoleUser, Content: content},
		},
		Instructions:       systemInstruction,
		Store:              true,
		MaxOutputTokens:    MaxOutputTokens,
		PreviousResponseID: previousResponseID,
		Tools:              toolDefs,
		Reasoning:          reasoning,
	}

	apiResponse, err := p.sendWithRetry(req, apiKey)
	if err != nil {
		return p.handleAPIError(b, c, err)
	}

	callCounts := make(map[string]int)
	var earlierText strings.Builder
	var thoughts []string
	addThoughts := func(r Response) {
		if s := r.ReasoningSummary(); s != "" {
			thoughts = append(thoughts, s)
		}
	}
	addThoughts(apiResponse)

	for round := range MaxToolCallRounds {
		var calls []OutputItem
		for _, item := range apiResponse.Output {
			if item.Type == TypeFunctionCall {
				calls = append(calls, item)
			}
		}
		if len(calls) == 0 {
			break
		}
		if text, _ := apiResponse.Text(); strings.TrimSpace(text) != "" {
			if earlierText.Len() > 0 {
				earlierText.WriteString("\n\n")
			}
			earlierText.WriteString(strings.TrimSpace(text))
		}

		tgUtils.SendActionAsync(b, c.EffectiveChat, gotgbot.ChatActionTyping)

		toolInputs := make([]any, len(calls))
		var wg sync.WaitGroup

		for i, call := range calls {
			if tool, ok := toolMap[call.Name]; ok {
				callCounts[call.Name]++
				if callCounts[call.Name] > tool.MaxCalls() {
					toolInputs[i] = FunctionCallOutput{
						Type:   TypeFunctionCallOutput,
						CallID: call.CallID,
						Output: fmt.Sprintf("Error: %s may only be called %d times per answer. Answer with the information you already have.", call.Name, tool.MaxCalls()),
					}
					continue
				}
			}
			wg.Add(1)
			go func(i int, call OutputItem) {
				defer wg.Done()
				// A panic here would kill the whole process; the handler-level
				// recover in bot/processor.go does not cover this goroutine.
				defer func() {
					if r := recover(); r != nil {
						log.Error().Interface("panic", r).Str("tool", call.Name).Msg("Tool panicked")
						toolInputs[i] = FunctionCallOutput{
							Type:   TypeFunctionCallOutput,
							CallID: call.CallID,
							Output: fmt.Sprintf("Error: tool panicked: %v", r),
						}
					}
				}()
				var toolOutput any
				if tool, ok := toolMap[call.Name]; !ok {
					toolOutput = fmt.Sprintf("Unknown tool: %s", call.Name)
				} else {
					result, execErr := tool.Execute(call.Arguments)
					if execErr != nil {
						toolOutput = fmt.Sprintf("Error: %v", execErr)
					} else {
						toolOutput = result
					}
				}
				toolInputs[i] = FunctionCallOutput{
					Type:   TypeFunctionCallOutput,
					CallID: call.CallID,
					Output: toolOutput,
				}
			}(i, call)
		}
		wg.Wait()

		toolReq := &Request{
			Model:              gptModel,
			Input:              toolInputs,
			Instructions:       systemInstruction,
			Store:              true,
			MaxOutputTokens:    MaxOutputTokens,
			PreviousResponseID: apiResponse.ID,
			Reasoning:          reasoning,
		}
		if round < MaxToolCallRounds-1 {
			for _, def := range toolDefs {
				if callCounts[def.Name] < toolMap[def.Name].MaxCalls() {
					toolReq.Tools = append(toolReq.Tools, def)
				}
			}
		}

		apiResponse, err = p.sendWithRetry(toolReq, apiKey)
		if err != nil {
			return p.handleAPIError(b, c, err)
		}
		addThoughts(apiResponse)
	}

	outputText, refusal := apiResponse.Text()
	segments := citations.Resolve(outputText)
	if strings.TrimSpace(plainText(segments)) == "" && earlierText.Len() > 0 {
		segments = citations.Resolve(earlierText.String())
	}

	if strings.TrimSpace(plainText(segments)) == "" && refusal == "" && apiResponse.IsEmptyFinalAnswer() {
		log.Info().
			Str("response_id", apiResponse.ID).
			Int64("chat_id", c.EffectiveChat.Id).
			Msg("GPT chose to stay silent")
		return tgUtils.AddReactionWithFallback(b, c.EffectiveMessage, "👍", nil)
	}

	if strings.TrimSpace(plainText(segments)) == "" {
		log.Error().
			Str("status", apiResponse.Status).
			Str("response_id", apiResponse.ID).
			Str("refusal", refusal).
			Msg("Got no answer from GPT")
		if refusal != "" {
			_, err := c.EffectiveMessage.ReplyMessage(b, fmt.Sprintf("❌ GPT verweigert die Antwort: %s", refusal), utils.DefaultSendOptions())
			return err
		}
		_, err := c.EffectiveMessage.ReplyMessage(b, "❌ Keine Antwort von GPT erhalten.", utils.DefaultSendOptions())
		return err
	}

	if apiResponse.Status == StatusIncomplete {
		log.Warn().Msg("GPT response is incomplete")
		segments = append(segments, citedSegment{text: " […]"})
	}

	var toolPrefix string
	if len(callCounts) > 0 {
		var prefix strings.Builder
		prefix.WriteString("⚒️")
		for _, t := range registeredTools {
			if callCounts[t.Definition().Name] > 0 {
				prefix.WriteString(t.Emoji())
			}
		}
		toolPrefix = prefix.String()
	}

	var allSearchResults []BraveWebResult
	richMedia := make(map[string]fetchedImage)
	for _, t := range registeredTools {
		if srt, ok := t.(SearchResultsTool); ok {
			allSearchResults = append(allSearchResults, srt.SearchResults()...)
		}
		if rmt, ok := t.(RichMediaTool); ok {
			maps.Copy(richMedia, rmt.RichMedia())
		}
	}

	if apiResponse.ID != "" {
		if saveErr := p.saveResponseID(c.EffectiveChat, apiResponse.ID, resetCount); saveErr != nil {
			log.Error().
				Err(saveErr).
				Int64("chat_id", c.EffectiveChat.Id).
				Msg("error saving GPT response ID")
		}
	}
	unlockConversation()

	hasInlineCitations := hasCitationLinks(segments)
	links := ""
	if !hasInlineCitations {
		links = searchLinks(allSearchResults)
	}

	if sendRich(b, c, segments, strings.Join(thoughts, "\n\n"), toolPrefix, links, richMedia) {
		return nil
	}
	for i := range segments {
		segments[i].text = stripRichMedia(segments[i].text)
	}
	if strings.TrimSpace(plainText(segments)) == "" {
		_, err := c.EffectiveMessage.ReplyMessage(b, "❌ Die Bilder konnten nicht gesendet werden.", utils.DefaultSendOptions())
		return err
	}

	if toolPrefix != "" {
		segments = append([]citedSegment{{text: toolPrefix + " "}}, segments...)
	}

	var output, parseMode string
	switch {
	case links != "":
		output = renderCitedHTML(segments, tgUtils.MaxMessageLength-len([]rune(links))-1) + "\n" + links
		parseMode = gotgbot.ParseModeHTML
	case hasInlineCitations:
		output = renderCitedHTML(segments, tgUtils.MaxMessageLength)
		parseMode = gotgbot.ParseModeHTML
	default:
		output = plainText(segments)
		if len([]rune(output)) > tgUtils.MaxMessageLength {
			output = utils.TruncateText(output, tgUtils.MaxMessageLength-3) + "..."
		}
	}

	_, err = c.EffectiveMessage.ReplyMessage(b, output, &gotgbot.SendMessageOpts{
		ReplyParameters: &gotgbot.ReplyParameters{
			AllowSendingWithoutReply: true,
		},
		LinkPreviewOptions: &gotgbot.LinkPreviewOptions{
			IsDisabled: true,
		},
		ParseMode: parseMode,
	})
	return err
}

func (p *Plugin) reset(b *gotgbot.Bot, c plugin.GobotContext) error {
	err := p.resetConversation(c.EffectiveChat)
	if err != nil {
		guid := xid.New().String()
		log.Error().
			Err(err).
			Str("guid", guid).
			Int64("chat_id", c.EffectiveChat.Id).
			Msg("error resetting GPT history")
		_, err := c.EffectiveMessage.ReplyMessage(b,
			fmt.Sprintf("❌ Fehler beim Zurücksetzen der GPT-History.%s", utils.EmbedGUID(guid)),
			utils.DefaultSendOptions(),
		)
		return err
	}
	return nil
}

func (p *Plugin) onReset(b *gotgbot.Bot, c plugin.GobotContext) error {
	if err := p.reset(b, c); err != nil {
		return err
	}
	return tgUtils.AddReactionWithFallback(b, c.EffectiveMessage, "👍", &tgUtils.ReactionFallbackOpts{
		Fallback: "✅",
	})
}

func (p *Plugin) onResetAndRun(b *gotgbot.Bot, c plugin.GobotContext) error {
	if err := p.reset(b, c); err != nil {
		return err
	}
	return p.onGPT(b, c)
}
