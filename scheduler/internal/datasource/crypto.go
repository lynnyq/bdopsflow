package datasource

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"sync"
)

type Crypto struct {
	currentKey []byte
	oldKeys    [][]byte
	mutex      sync.RWMutex
}

func NewCrypto(key string) (*Crypto, error) {
	keyBytes, err := parseEncryptionKey(key)
	if err != nil {
		return nil, err
	}
	return &Crypto{
		currentKey: keyBytes,
		oldKeys:    nil,
	}, nil
}

// parseEncryptionKey 解析加密密钥，兼容两种格式：
//  1. base64 编码的 32 字节密钥（推荐，随机密钥含不可打印字节，必须编码后存入配置）；
//  2. 原始 32 字节字符串（向后兼容历史配置与默认值）。
//
// 仅当 base64 解码成功且结果恰好为 32 字节时采用解码值，否则按原始字符串校验长度。
func parseEncryptionKey(key string) ([]byte, error) {
	if decoded, err := base64.StdEncoding.DecodeString(key); err == nil && len(decoded) == 32 {
		return decoded, nil
	}
	keyBytes := []byte(key)
	if len(keyBytes) != 32 {
		return nil, fmt.Errorf("encryption key must be 32 bytes (or a base64-encoded 32-byte key), got %d", len(keyBytes))
	}
	return keyBytes, nil
}

func (c *Crypto) Encrypt(plaintext string) (string, error) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()

	block, err := aes.NewCipher(c.currentKey)
	if err != nil {
		return "", fmt.Errorf("failed to create cipher: %w", err)
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("failed to create GCM: %w", err)
	}

	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("failed to generate nonce: %w", err)
	}

	ciphertext := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.StdEncoding.EncodeToString(ciphertext), nil
}

func (c *Crypto) Decrypt(ciphertext string) (string, error) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()

	data, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		return "", fmt.Errorf("failed to decode base64: %w", err)
	}

	plain, err := c.decryptWithKey(c.currentKey, data)
	if err == nil {
		return plain, nil
	}

	for _, key := range c.oldKeys {
		plain, err = c.decryptWithKey(key, data)
		if err == nil {
			return plain, nil
		}
	}

	return "", fmt.Errorf("all keys failed to decrypt")
}

func (c *Crypto) decryptWithKey(key []byte, data []byte) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}

	nonceSize := gcm.NonceSize()
	if len(data) < nonceSize {
		return "", fmt.Errorf("ciphertext too short")
	}

	nonce, ciphertext := data[:nonceSize], data[nonceSize:]
	plaintext, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", err
	}

	return string(plaintext), nil
}

func (c *Crypto) RotateKey(newKey string) error {
	keyBytes, err := parseEncryptionKey(newKey)
	if err != nil {
		return err
	}

	c.mutex.Lock()
	defer c.mutex.Unlock()

	if c.currentKey != nil {
		c.oldKeys = append([][]byte{c.currentKey}, c.oldKeys...)
	}
	c.currentKey = keyBytes
	return nil
}

func GenerateEncryptionKey() ([]byte, error) {
	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, err
	}
	return key, nil
}
