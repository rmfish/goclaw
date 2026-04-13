package wechat

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"os"
	"sync"
	"time"

	wechatbot "github.com/corespeed-io/wechatbot/golang"
	"github.com/google/uuid"
	qrcode "github.com/skip2/go-qrcode"

	"github.com/nextlevelbuilder/goclaw/internal/bus"
	"github.com/nextlevelbuilder/goclaw/internal/channels"
	"github.com/nextlevelbuilder/goclaw/internal/gateway"
	"github.com/nextlevelbuilder/goclaw/internal/store"
	goclawprotocol "github.com/nextlevelbuilder/goclaw/pkg/protocol"
)

const qrSessionTimeout = 3 * time.Minute

type cancelEntry struct {
	cancel context.CancelFunc
}

// QRMethods handles wechat.qr.start for instance authentication.
type QRMethods struct {
	instanceStore  store.ChannelInstanceStore
	msgBus         *bus.MessageBus
	activeSessions sync.Map // instanceID (string) -> *cancelEntry
}

func NewQRMethods(instanceStore store.ChannelInstanceStore, msgBus *bus.MessageBus) *QRMethods {
	return &QRMethods{instanceStore: instanceStore, msgBus: msgBus}
}

func (m *QRMethods) Register(router *gateway.MethodRouter) {
	router.Register(goclawprotocol.MethodWeChatQRStart, m.handleQRStart)
}

func (m *QRMethods) handleQRStart(ctx context.Context, client *gateway.Client, req *goclawprotocol.RequestFrame) {
	var params struct {
		InstanceID  string `json:"instance_id"`
		ForceReauth bool   `json:"force_reauth"`
	}
	if req.Params != nil {
		_ = json.Unmarshal(req.Params, &params)
	}

	instID, err := uuid.Parse(params.InstanceID)
	if err != nil {
		client.SendResponse(goclawprotocol.NewErrorResponse(req.ID, goclawprotocol.ErrInvalidRequest, "invalid instance_id"))
		return
	}

	inst, err := m.instanceStore.Get(ctx, instID)
	if err != nil || inst.ChannelType != channels.TypeWeChat {
		client.SendResponse(goclawprotocol.NewErrorResponse(req.ID, goclawprotocol.ErrNotFound, "wechat instance not found"))
		return
	}

	qrCtx, cancel := context.WithTimeout(ctx, qrSessionTimeout)
	entry := &cancelEntry{cancel: cancel}
	if prev, loaded := m.activeSessions.Swap(params.InstanceID, entry); loaded {
		if prevEntry, ok := prev.(*cancelEntry); ok {
			prevEntry.cancel()
		}
	}

	client.SendResponse(goclawprotocol.NewOKResponse(req.ID, map[string]any{"status": "started"}))
	go m.runQRFlow(qrCtx, entry, client, params.InstanceID, instID, inst.Name, params.ForceReauth)
}

func (m *QRMethods) runQRFlow(ctx context.Context, entry *cancelEntry, client *gateway.Client, instanceIDStr string, instanceID uuid.UUID, name string, forceReauth bool) {
	defer entry.cancel()
	defer m.activeSessions.CompareAndDelete(instanceIDStr, entry)

	credPath := credentialsPathForName(name, "")
	if forceReauth {
		if err := os.Remove(credPath); err != nil && !os.IsNotExist(err) {
			slog.Warn("wechat QR: remove old credentials failed", "instance", instanceIDStr, "error", err)
		}
	}

	qrShown := false
	bot := wechatbot.New(wechatbot.Options{
		CredPath: credPath,
		LogLevel: "info",
		OnQRURL: func(url string) {
			png, err := qrcode.Encode(url, qrcode.Medium, 256)
			if err != nil {
				slog.Warn("wechat QR: png encode failed", "instance", instanceIDStr, "error", err)
				return
			}
			qrShown = true
			client.SendEvent(goclawprotocol.EventFrame{
				Type:  goclawprotocol.FrameTypeEvent,
				Event: goclawprotocol.EventWeChatQRCode,
				Payload: map[string]any{
					"instance_id": instanceIDStr,
					"png_b64":     base64.StdEncoding.EncodeToString(png),
				},
			})
		},
		OnError: func(err error) {
			slog.Warn("wechat QR: sdk error", "instance", instanceIDStr, "error", err)
		},
	})

	creds, err := bot.Login(ctx, forceReauth)
	if err != nil {
		client.SendEvent(*goclawprotocol.NewEvent(goclawprotocol.EventWeChatQRDone, map[string]any{
			"instance_id": instanceIDStr,
			"success":     false,
			"error":       err.Error(),
		}))
		return
	}

	credsJSON, err := json.Marshal(map[string]any{
		"token":      creds.Token,
		"base_url":   creds.BaseURL,
		"account_id": creds.AccountID,
		"user_id":    creds.UserID,
	})
	if err != nil {
		client.SendEvent(*goclawprotocol.NewEvent(goclawprotocol.EventWeChatQRDone, map[string]any{
			"instance_id": instanceIDStr,
			"success":     false,
			"error":       "failed to serialize credentials",
		}))
		return
	}

	if err := m.instanceStore.Update(ctx, instanceID, map[string]any{
		"credentials": string(credsJSON),
	}); err != nil {
		client.SendEvent(*goclawprotocol.NewEvent(goclawprotocol.EventWeChatQRDone, map[string]any{
			"instance_id": instanceIDStr,
			"success":     false,
			"error":       "failed to save credentials",
		}))
		return
	}

	if m.msgBus != nil {
		m.msgBus.Broadcast(bus.Event{
			Name:    goclawprotocol.EventCacheInvalidate,
			Payload: bus.CacheInvalidatePayload{Kind: bus.CacheKindChannelInstances},
		})
	}

	client.SendEvent(*goclawprotocol.NewEvent(goclawprotocol.EventWeChatQRDone, map[string]any{
		"instance_id":       instanceIDStr,
		"success":           true,
		"already_connected": !forceReauth && !qrShown,
	}))
}
