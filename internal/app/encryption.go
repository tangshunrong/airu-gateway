package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/secretbox"
)

func encryptionOptions(src config.EncryptionConfig) secretbox.Options {
	return secretbox.Options{
		KeySource: src.KeySource, KeyFile: src.KeyFile, PreviousKeyFiles: src.PreviousKeyFiles, VaultAddr: src.VaultAddr,
		VaultSecretPath: src.VaultSecretPath, VaultKeyField: src.VaultKeyField, VaultTransitKey: src.VaultTransitKey,
		AWSRegion: src.AWSRegion, AWSKMSKeyID: src.AWSKMSKeyID, AWSEndpoint: src.AWSEndpoint,
	}
}

// readRawEncryptionConfig extracts the plaintext encryption block from config.json without decrypting secrets.
func readRawEncryptionConfig(configPath string) (config.EncryptionConfig, error) {
	if strings.TrimSpace(configPath) == "" {
		return config.DefaultEncryption(), nil
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		if os.IsNotExist(err) {
			return config.DefaultEncryption(), nil
		}
		return config.DefaultEncryption(), err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var raw map[string]any
	if err := dec.Decode(&raw); err != nil {
		return config.DefaultEncryption(), nil // let normal config parsing report JSON errors
	}
	encRaw, ok := raw["encryption"]
	if !ok || encRaw == nil {
		return config.DefaultEncryption(), nil
	}
	cfg, err := config.NormalizeConfig(map[string]any{"encryption": encRaw})
	if err != nil {
		return config.DefaultEncryption(), fmt.Errorf("encryption 配置无效：%v", err)
	}
	return cfg.Encryption, nil
}

// InitEncryptionForConfig builds and installs the process-wide static encryption codec based on the
// encryption block in configPath and environment variables (AIRU_MASTER_KEY, VAULT_ADDR/token, AWS creds).
func InitEncryptionForConfig(configPath string) error {
	encCfg, err := readRawEncryptionConfig(configPath)
	if err != nil {
		return err
	}
	if !encCfg.Enabled {
		// Decryption stays available when key material is present, so previously sealed config/api-key
		// files can still be loaded and re-saved as plaintext after disabling encryption or before
		// switching key sources. New writes are not sealed in this mode.
		if codec, err := secretbox.Build(encryptionOptions(encCfg), os.Getenv); err == nil {
			secretbox.SetCodec(secretbox.NewDecryptOnly(codec))
		} else {
			secretbox.SetCodec(nil)
		}
		return nil
	}
	codec, err := secretbox.Build(encryptionOptions(encCfg), os.Getenv)
	if err != nil {
		secretbox.SetCodec(nil)
		return fmt.Errorf("初始化静态加密失败：%v", err)
	}
	secretbox.SetCodec(codec)
	return nil
}

// RekeyAPIKeys loads api-keys.json (decrypting with the active key ring) and re-saves it with the primary codec.
func RekeyAPIKeys(dataDir string) (int, error) {
	if strings.TrimSpace(dataDir) == "" {
		return 0, nil
	}
	store := NewAPIKeyStore(dataDir)
	if lerr := store.LoadErr(); lerr != "" {
		return 0, errors.New(lerr)
	}
	n, err := store.Rekey()
	if err != nil {
		return 0, fmt.Errorf("重新加密 api-keys.json 失败：%v", err)
	}
	return n, nil
}
