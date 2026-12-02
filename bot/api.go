// Package bot is Relay's Telegram bot: alerts with buttons for the admin and
// resellers, a few commands, a daily report and a daily backup file.
package bot

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"time"
)

// apiError is an error answer from Telegram.
type apiError struct {
	Code int
	Text string
}

func (e *apiError) Error() string { return fmt.Sprintf("telegram: %s", e.Text) }

// api calls the Telegram Bot API.
type api struct {
	token string
	http  *http.Client
	base  string
}

func newAPI(token string) *api {
	return &api{token: token, base: "https://api.telegram.org", http: &http.Client{Timeout: 60 * time.Second}}
}

func (a *api) call(method string, params map[string]any, out any) error {
	body, _ := json.Marshal(params)
	resp, err := a.http.Post(a.base+"/bot"+a.token+"/"+method, "application/json", bytes.NewReader(body))
	if err != nil {
		return errors.New("telegram: network error")
	}
	defer resp.Body.Close()
	return decode(resp.Body, out)
}

func decode(r io.Reader, out any) error {
	var envelope struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		ErrorCode   int             `json:"error_code"`
		Description string          `json:"description"`
	}
	if err := json.NewDecoder(io.LimitReader(r, 8<<20)).Decode(&envelope); err != nil {
		return errors.New("telegram: bad answer")
	}
	if !envelope.OK {
		return &apiError{Code: envelope.ErrorCode, Text: envelope.Description}
	}
	if out != nil {
		return json.Unmarshal(envelope.Result, out)
	}
	return nil
}

// sendDocument uploads a file to a chat.
func (a *api) sendDocument(chatID int64, name string, data []byte, caption string) error {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	w.WriteField("chat_id", strconv.FormatInt(chatID, 10))
	w.WriteField("caption", caption)
	w.WriteField("parse_mode", "HTML")
	part, _ := w.CreateFormFile("document", name)
	part.Write(data)
	w.Close()
	resp, err := a.http.Post(a.base+"/bot"+a.token+"/sendDocument", w.FormDataContentType(), &buf)
	if err != nil {
		return errors.New("telegram: network error")
	}
	defer resp.Body.Close()
	return decode(resp.Body, nil)
}

// Button is one inline button: Data for a callback, or URL to open.
type Button struct{ Text, Data, URL string }

func markup(rows [][]Button) any {
	if len(rows) == 0 {
		return nil
	}
	var out [][]map[string]string
	for _, row := range rows {
		var r []map[string]string
		for _, b := range row {
			if b.URL != "" {
				r = append(r, map[string]string{"text": b.Text, "url": b.URL})
			} else {
				r = append(r, map[string]string{"text": b.Text, "callback_data": b.Data})
			}
		}
		if len(r) > 0 {
			out = append(out, r)
		}
	}
	return map[string]any{"inline_keyboard": out}
}

type update struct {
	UpdateID int64 `json:"update_id"`
	Message  *struct {
		Text string `json:"text"`
		Chat struct {
			ID        int64  `json:"id"`
			Type      string `json:"type"`
			FirstName string `json:"first_name"`
			LastName  string `json:"last_name"`
			Username  string `json:"username"`
		} `json:"chat"`
	} `json:"message"`
	Callback *struct {
		ID      string `json:"id"`
		Data    string `json:"data"`
		Message *struct {
			MessageID int64 `json:"message_id"`
			Chat      struct {
				ID int64 `json:"id"`
			} `json:"chat"`
		} `json:"message"`
	} `json:"callback_query"`
}
