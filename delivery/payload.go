package delivery

import (
	"encoding/json"

	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/utils"
)

// Payload is the part of an email that is only needed until it is sent.
type Payload struct {
	HTML           string                   `json:"html,omitempty"`
	Text           string                   `json:"text,omitempty"`
	ReplyTo        string                   `json:"reply_to,omitempty"`
	UnsubscribeURL string                   `json:"unsubscribe_url,omitempty"`
	Attachments    []models.EmailAttachment `json:"attachments,omitempty"`
	References     []string                 `json:"references,omitempty"`
	FixedFrom      bool                     `json:"fixed_from,omitempty"` // the request or template set the sender
}

// Seal encrypts a payload for the queue.
func (p Payload) Seal() ([]byte, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	enc, err := utils.NewEncryptionService()
	if err != nil {
		return nil, err
	}
	s, err := enc.Encrypt(string(raw))
	return []byte(s), err
}

func openPayload(b []byte) (Payload, error) {
	var p Payload
	enc, err := utils.NewEncryptionService()
	if err != nil {
		return p, err
	}
	s, err := enc.Decrypt(string(b))
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal([]byte(s), &p)
}
