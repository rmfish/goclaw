package wechat

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	wechatbot "github.com/corespeed-io/wechatbot/golang"

	"github.com/nextlevelbuilder/goclaw/internal/bus"
	"github.com/nextlevelbuilder/goclaw/internal/channels"
	chmedia "github.com/nextlevelbuilder/goclaw/internal/channels/media"
	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

const (
	pairingDebounceTime  = 60 * time.Second
	mediaCleanupDelay    = 5 * time.Minute
	emptyMessageSentinel = "[empty message]"
)

// Channel connects to WeChat via the wechatbot long-poll SDK.
type Channel struct {
	*channels.BaseChannel
	config config.WeChatConfig

	mu sync.RWMutex

	bot            *wechatbot.Bot
	preloadedCreds *wechatbot.Credentials
	credPath       string
	ctx            context.Context
	cancel         context.CancelFunc
}

func New(cfg config.WeChatConfig, msgBus *bus.MessageBus, pairingSvc store.PairingStore) *Channel {
	base := channels.NewBaseChannel(channels.TypeWeChat, msgBus, cfg.AllowFrom)

	if cfg.DMPolicy == "" {
		cfg.DMPolicy = "pairing"
	}
	base.ValidatePolicy(cfg.DMPolicy, "")

	ch := &Channel{
		BaseChannel: base,
		config:      cfg,
	}
	ch.SetPairingService(pairingSvc)
	return ch
}

// BlockReplyEnabled returns the per-channel block_reply override (nil = inherit gateway default).
func (c *Channel) BlockReplyEnabled() *bool { return c.config.BlockReply }

// SetPreloadedCredentials sets credentials loaded from the DB instance record.
func (c *Channel) SetPreloadedCredentials(creds *wechatbot.Credentials) {
	c.preloadedCreds = creds
}

// Start authenticates and starts the long-poll receive loop.
func (c *Channel) Start(ctx context.Context) error {
	c.MarkStarting("Connecting to WeChat")

	c.credPath = credentialsPathForName(c.Name(), c.config.CredentialsPath)
	if err := c.ensureStoredCredentials(); err != nil {
		c.MarkFailed("Failed to prepare credentials", err.Error(), channels.ChannelFailureKindConfig, false)
		return err
	}

	opts := wechatbot.Options{
		CredPath: c.credPath,
		LogLevel: "info",
		OnError: func(err error) {
			slog.Warn("wechat sdk error", "channel", c.Name(), "error", err)
		},
	}
	if c.preloadedCreds != nil && c.preloadedCreds.BaseURL != "" {
		opts.BaseURL = c.preloadedCreds.BaseURL
	}

	bot := wechatbot.New(opts)
	bot.OnMessage(c.handleIncomingMessage)

	loginCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	creds, err := bot.Login(loginCtx, false)
	if err != nil {
		c.MarkFailed("WeChat login failed", err.Error(), channels.ChannelFailureKindAuth, false)
		return fmt.Errorf("wechat login: %w", err)
	}

	runCtx, runCancel := context.WithCancel(ctx)

	c.mu.Lock()
	c.bot = bot
	c.ctx = runCtx
	c.cancel = runCancel
	c.mu.Unlock()

	c.SetRunning(true)
	c.MarkHealthy("Connected to WeChat")

	go c.runLoop(runCtx, bot)

	slog.Info("wechat channel started", "channel", c.Name(), "user_id", creds.UserID)
	return nil
}

func (c *Channel) runLoop(ctx context.Context, bot *wechatbot.Bot) {
	if err := bot.Run(ctx); err != nil && ctx.Err() == nil {
		slog.Error("wechat channel run loop exited", "channel", c.Name(), "error", err)
		c.MarkFailed("WeChat polling stopped", err.Error(), channels.ChannelFailureKindNetwork, true)
	}
}

// Stop gracefully stops polling.
func (c *Channel) Stop(_ context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.cancel != nil {
		c.cancel()
	}
	if c.bot != nil {
		c.bot.Stop()
	}
	c.bot = nil
	c.ctx = nil
	c.cancel = nil
	c.SetRunning(false)
	c.MarkStopped("Stopped")
	return nil
}

// Send delivers an outbound message to WeChat.
func (c *Channel) Send(ctx context.Context, msg bus.OutboundMessage) error {
	bot := c.currentBot()
	if bot == nil {
		return fmt.Errorf("wechat not connected")
	}
	if msg.ChatID == "" {
		return fmt.Errorf("wechat chat_id is required")
	}

	defer func() {
		if err := bot.StopTyping(ctx, msg.ChatID); err != nil {
			slog.Debug("wechat stop typing failed", "channel", c.Name(), "chat_id", msg.ChatID, "error", err)
		}
	}()

	text := msg.Content
	for i, att := range msg.Media {
		data, err := os.ReadFile(att.URL)
		if err != nil {
			return fmt.Errorf("read media file: %w", err)
		}
		caption := att.Caption
		if caption == "" && i == 0 && text != "" {
			caption = text
		}
		content := buildSendContent(data, att.ContentType, filepath.Base(att.URL), caption)
		if err := bot.SendMedia(ctx, msg.ChatID, content); err != nil {
			return fmt.Errorf("send wechat media: %w", err)
		}
		if i == 0 && caption == text {
			text = ""
		}
	}

	if text != "" {
		if err := bot.Send(ctx, msg.ChatID, text); err != nil {
			return fmt.Errorf("send wechat text: %w", err)
		}
	}

	return nil
}

func (c *Channel) currentBot() *wechatbot.Bot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.bot
}

func (c *Channel) handleIncomingMessage(msg *wechatbot.IncomingMessage) {
	if msg == nil {
		return
	}

	ctx := store.WithTenantID(context.Background(), c.TenantID())
	senderID := msg.UserID
	chatID := msg.UserID

	if !c.checkDMPolicy(ctx, senderID, chatID) {
		return
	}
	if !c.IsAllowed(senderID) {
		slog.Info("wechat message rejected by allowlist", "sender_id", senderID, "channel", c.Name())
		return
	}

	bot := c.currentBot()
	if bot != nil {
		if err := bot.SendTyping(ctx, senderID); err != nil {
			slog.Debug("wechat send typing failed", "sender_id", senderID, "error", err)
		}
	}

	content := buildInboundText(msg)
	mediaList, mediaFiles := c.downloadMedia(ctx, msg)
	if content == "" && len(mediaFiles) == 0 {
		return
	}
	if content == "" {
		content = emptyMessageSentinel
	}

	if len(mediaList) > 0 {
		tags := chmedia.BuildMediaTags(mediaList)
		if tags != "" {
			if content != emptyMessageSentinel {
				content = tags + "\n\n" + content
			} else {
				content = tags
			}
		}
	}

	if cc := c.ContactCollector(); cc != nil {
		cc.EnsureContact(ctx, c.Type(), c.Name(), senderID, senderID, "", "", "direct", "user", "", "")
	}

	c.Bus().PublishInbound(bus.InboundMessage{
		Channel:  c.Name(),
		SenderID: senderID,
		ChatID:   chatID,
		Content:  content,
		Media:    mediaFiles,
		PeerKind: "direct",
		UserID:   senderID,
		AgentID:  c.AgentID(),
		TenantID: c.TenantID(),
		Metadata: map[string]string{
			"user_id": senderID,
			"type":    string(msg.Type),
		},
	})
}

func (c *Channel) downloadMedia(ctx context.Context, msg *wechatbot.IncomingMessage) ([]chmedia.MediaInfo, []bus.MediaFile) {
	bot := c.currentBot()
	if bot == nil || msg == nil {
		return nil, nil
	}

	type rawRef struct {
		kind     string
		fileName string
		media    *wechatbot.CDNMedia
		aesKey   string
		text     string
	}

	var refs []rawRef
	for _, item := range msg.Images {
		refs = append(refs, rawRef{
			kind:   chmedia.TypeImage,
			media:  item.Media,
			aesKey: item.AESKey,
		})
	}
	for _, item := range msg.Files {
		refs = append(refs, rawRef{
			kind:     chmedia.TypeDocument,
			fileName: item.FileName,
			media:    item.Media,
		})
	}
	for _, item := range msg.Videos {
		refs = append(refs, rawRef{
			kind:  chmedia.TypeVideo,
			media: item.Media,
		})
	}
	for _, item := range msg.Voices {
		refs = append(refs, rawRef{
			kind:  chmedia.TypeVoice,
			media: item.Media,
			text:  item.Text,
		})
	}

	var (
		results []chmedia.MediaInfo
		files   []bus.MediaFile
		paths   []string
	)

	for _, ref := range refs {
		if ref.media == nil {
			continue
		}
		data, err := bot.DownloadRaw(ctx, ref.media, ref.aesKey)
		if err != nil {
			slog.Warn("wechat media download failed", "channel", c.Name(), "kind", ref.kind, "error", err)
			continue
		}
		fileName := ref.fileName
		if fileName == "" {
			fileName = defaultFileName(ref.kind)
		}
		mimeType := detectMediaMime(ref.kind, fileName)
		tmpPath, err := writeTempMedia(fileName, data)
		if err != nil {
			slog.Warn("wechat media temp file failed", "channel", c.Name(), "file", fileName, "error", err)
			continue
		}
		paths = append(paths, tmpPath)
		info := chmedia.MediaInfo{
			Type:        ref.kind,
			FilePath:    tmpPath,
			ContentType: mimeType,
			FileName:    fileName,
			FileSize:    int64(len(data)),
			Transcript:  ref.text,
		}
		results = append(results, info)
		files = append(files, bus.MediaFile{Path: tmpPath, MimeType: mimeType})
	}

	scheduleMediaCleanup(paths, mediaCleanupDelay)
	return results, files
}

func buildInboundText(msg *wechatbot.IncomingMessage) string {
	if msg == nil {
		return ""
	}
	text := strings.TrimSpace(msg.Text)
	if msg.QuotedMessage != nil {
		quoted := msg.QuotedMessage.Text
		if quoted == "" {
			quoted = msg.QuotedMessage.Title
		}
		quoted = strings.TrimSpace(quoted)
		switch {
		case quoted != "" && text != "":
			return fmt.Sprintf("[Replying to: %s]\n%s", quoted, text)
		case quoted != "":
			return fmt.Sprintf("[Replying to: %s]", quoted)
		}
	}
	return text
}

func buildSendContent(data []byte, contentType, fileName, caption string) wechatbot.SendContent {
	if contentType == "" && fileName != "" {
		contentType = chmedia.DetectMIMEType(fileName)
	}
	switch {
	case strings.HasPrefix(contentType, "image/"):
		return wechatbot.SendContent{Image: data, Caption: caption}
	case strings.HasPrefix(contentType, "video/"):
		return wechatbot.SendContent{Video: data, Caption: caption}
	default:
		if fileName == "" {
			fileName = "file.bin"
		}
		return wechatbot.SendContent{File: data, FileName: fileName, Caption: caption}
	}
}

func detectMediaMime(kind, fileName string) string {
	switch kind {
	case chmedia.TypeVoice:
		return "audio/silk"
	case chmedia.TypeVideo:
		if mt := mime.TypeByExtension(strings.ToLower(filepath.Ext(fileName))); mt != "" {
			return mt
		}
		return "video/mp4"
	case chmedia.TypeImage:
		if mt := mime.TypeByExtension(strings.ToLower(filepath.Ext(fileName))); mt != "" {
			return mt
		}
		return "image/jpeg"
	default:
		return chmedia.DetectMIMEType(fileName)
	}
}

func defaultFileName(kind string) string {
	switch kind {
	case chmedia.TypeImage:
		return "image.jpg"
	case chmedia.TypeVideo:
		return "video.mp4"
	case chmedia.TypeVoice:
		return "voice.silk"
	default:
		return "file.bin"
	}
}

func writeTempMedia(fileName string, data []byte) (string, error) {
	ext := filepath.Ext(fileName)
	if ext == "" {
		ext = ".bin"
	}
	tmpFile, err := os.CreateTemp("", "goclaw_wechat_*"+ext)
	if err != nil {
		return "", err
	}
	defer tmpFile.Close()
	if _, err := tmpFile.Write(data); err != nil {
		return "", err
	}
	return tmpFile.Name(), nil
}

func scheduleMediaCleanup(paths []string, delay time.Duration) {
	if len(paths) == 0 {
		return
	}
	time.AfterFunc(delay, func() {
		for _, p := range paths {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				slog.Debug("wechat temp media cleanup failed", "path", p, "error", err)
			}
		}
	})
}

func (c *Channel) checkDMPolicy(ctx context.Context, senderID, chatID string) bool {
	result := c.CheckDMPolicy(ctx, senderID, c.config.DMPolicy)
	switch result {
	case channels.PolicyAllow:
		return true
	case channels.PolicyNeedsPairing:
		c.sendPairingReply(ctx, senderID, chatID)
		return false
	default:
		slog.Debug("wechat DM rejected by policy", "sender_id", senderID, "policy", c.config.DMPolicy)
		return false
	}
}

func (c *Channel) sendPairingReply(ctx context.Context, senderID, chatID string) {
	ps := c.PairingService()
	bot := c.currentBot()
	if ps == nil || bot == nil {
		return
	}
	if !c.CanSendPairingNotif(senderID, pairingDebounceTime) {
		return
	}

	code, err := ps.RequestPairing(ctx, senderID, c.Name(), chatID, "default", nil)
	if err != nil {
		slog.Warn("wechat pairing request failed", "sender_id", senderID, "error", err)
		return
	}

	replyText := fmt.Sprintf(
		"GoClaw: access not configured.\n\nYour WeChat user id: %s\n\nPairing code: %s\n\nAsk the bot owner to approve with:\n  goclaw pairing approve %s",
		senderID, code, code,
	)
	if err := bot.Send(ctx, chatID, replyText); err != nil {
		slog.Warn("wechat pairing reply failed", "sender_id", senderID, "error", err)
		return
	}
	c.MarkPairingNotifSent(senderID)
}

func credentialsPathForName(name, override string) string {
	if override != "" {
		return config.ExpandHome(override)
	}
	if name == "" {
		name = channels.TypeWeChat
	}
	return filepath.Join(config.ResolvedDataDirFromEnv(), "channels", "wechat", name, "credentials.json")
}

func credentialsFileExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func (c *Channel) ensureStoredCredentials() error {
	if c.preloadedCreds == nil {
		return nil
	}
	if credentialsFileExists(c.credPath) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(c.credPath), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c.preloadedCreds, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(c.credPath, data, 0o600)
}
