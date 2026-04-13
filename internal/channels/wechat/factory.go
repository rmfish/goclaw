package wechat

import (
	"encoding/json"
	"fmt"

	wechatbot "github.com/corespeed-io/wechatbot/golang"

	"github.com/nextlevelbuilder/goclaw/internal/bus"
	"github.com/nextlevelbuilder/goclaw/internal/channels"
	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

type wechatCreds struct {
	Token     string `json:"token"`
	BaseURL   string `json:"base_url,omitempty"`
	AccountID string `json:"account_id,omitempty"`
	UserID    string `json:"user_id,omitempty"`
}

type wechatInstanceConfig struct {
	DMPolicy        string   `json:"dm_policy,omitempty"`
	AllowFrom       []string `json:"allow_from,omitempty"`
	CredentialsPath string   `json:"credentials_path,omitempty"`
	BlockReply      *bool    `json:"block_reply,omitempty"`
}

// Factory creates a WeChat channel from DB instance data.
func Factory(name string, creds json.RawMessage, cfg json.RawMessage,
	msgBus *bus.MessageBus, pairingSvc store.PairingStore) (channels.Channel, error) {

	var c wechatCreds
	if len(creds) > 0 {
		if err := json.Unmarshal(creds, &c); err != nil {
			return nil, fmt.Errorf("decode wechat credentials: %w", err)
		}
	}

	var ic wechatInstanceConfig
	if len(cfg) > 0 {
		if err := json.Unmarshal(cfg, &ic); err != nil {
			return nil, fmt.Errorf("decode wechat config: %w", err)
		}
	}

	credPath := credentialsPathForName(name, ic.CredentialsPath)
	if c.Token == "" && !credentialsFileExists(credPath) {
		// Not ready yet: QR login will save credentials and trigger reload.
		return nil, nil
	}

	wechatCfg := config.WeChatConfig{
		Enabled:         true,
		AllowFrom:       ic.AllowFrom,
		DMPolicy:        ic.DMPolicy,
		CredentialsPath: ic.CredentialsPath,
		BlockReply:      ic.BlockReply,
	}

	ch := New(wechatCfg, msgBus, pairingSvc)
	ch.SetName(name)
	if c.Token != "" {
		ch.SetPreloadedCredentials(&wechatbot.Credentials{
			Token:     c.Token,
			BaseURL:   c.BaseURL,
			AccountID: c.AccountID,
			UserID:    c.UserID,
		})
	}
	return ch, nil
}
