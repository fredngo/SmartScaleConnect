package xiaomi

import (
	"bytes"
	"crypto/md5"
	"crypto/rand"
	"crypto/rc4"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"

	"github.com/AlexxIT/SmartScaleConnect/pkg/core"
)

const (
	AppXiaomiHome = "xiaomiio"
	AppMiFitness  = "miothealth"
)

func (c *Client) Login(username, password string) error {
	res1, err := c.serviceLogin()
	if err != nil {
		return err
	}

	res2, err := c.serviceLogin2(res1, username, password)
	if err != nil {
		return err
	}

	if res2.NotificationUrl != "" {
		log.Printf("Xiaomi 2FA: following notification URL")

		req, err := http.NewRequest("GET", res2.NotificationUrl, nil)
		if err != nil {
			return err
		}

		res, err := c.client.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()

		body, err := io.ReadAll(res.Body)

		if err != nil {
			return err
		}
		contentType := res.Header.Get("Content-Type")

		log.Printf(
			"Xiaomi 2FA response: status=%s finalURL=%s contentType=%q bodyBytes=%d",
			res.Status,
			res.Request.URL.String(),
			contentType,
			len(body),
		)

		html := string(body)

		keywords := []string{
			"authStart",
			"authEnd",
			"serviceLoginAuth2",
			"serviceLoginAuth2/end",
			"sts.api.io.mi.com",
			"notificationUrl",
			"ssecurity",
			"extension-pragma",
		}

		for _, keyword := range keywords {
			if strings.Contains(html, keyword) {
				log.Printf("Xiaomi 2FA HTML contains: %q", keyword)
			}
		}

		return errors.New("xiaomi: 2FA diagnostic complete")
	}

	return c.serviceLogin3(res2.Location)
}

type loginResponse1 struct {
	//ServiceParam   string      `json:"serviceParam"`
	Qs string `json:"qs"`
	//Code           int         `json:"code"`
	//Description    string      `json:"description"`
	//SecurityStatus int         `json:"securityStatus"`
	Sign string `json:"_sign"`
	Sid  string `json:"sid"`
	//Result         string      `json:"result"`
	//CaptchaUrl     interface{} `json:"captchaUrl"`
	Callback string `json:"callback"`
	//Location       string      `json:"location"`
	//Pwd            int         `json:"pwd"`
	//Child          int         `json:"child"`
	//Desc           string      `json:"desc"`
}

func (c *Client) serviceLogin() (*loginResponse1, error) {
	res, err := c.client.Get("https://account.xiaomi.com/pass/serviceLogin?_json=true&sid=" + c.sid)
	if err != nil {
		return nil, err
	}

	body, err := readLoginResponse(res)
	if err != nil {
		return nil, err
	}

	var res1 loginResponse1
	if err = json.Unmarshal(body, &res1); err != nil {
		return nil, err
	}

	log.Printf(
		"Xiaomi initial login: sid=%q callbackPresent=%t qsPresent=%t signPresent=%t",
		res1.Sid,
		res1.Callback != "",
		res1.Qs != "",
		res1.Sign != "",
	)

	return &res1, nil
}

type loginResponse2 struct {
	Ssecurity       []byte `json:"ssecurity"`
	PassToken       string `json:"passToken"`
	UserId          int64  `json:"userId"`
	Location        string `json:"location"`
	NotificationUrl string `json:"notificationUrl"`
	// Diagnostic fields. Do not print their sensitive contents.
	Code           int    `json:"code"`
	Result         string `json:"result"`
	Description    string `json:"description"`
	Desc           string `json:"desc"`
	CaptchaUrl     string `json:"captchaUrl"`
	SecurityStatus int    `json:"securityStatus"`
}

func (c *Client) serviceLogin2(res1 *loginResponse1, username, password string) (*loginResponse2, error) {
	hash := fmt.Sprintf("%X", md5.Sum([]byte(password)))

	form := url.Values{
		"_json":    {"true"},
		"hash":     {hash},
		"sid":      {res1.Sid},
		"callback": {res1.Callback},
		"_sign":    {res1.Sign},
		"qs":       {res1.Qs},
		"user":     {username},
	}

	req, err := http.NewRequest(
		"POST", "https://account.xiaomi.com/pass/serviceLoginAuth2", strings.NewReader(form.Encode()),
	)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Cookie", "deviceId="+core.RandString(16, 62))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	res, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}

	body, err := readLoginResponse(res)
	if err != nil {
		return nil, err
	}

	var res2 loginResponse2
	if err = json.Unmarshal(body, &res2); err != nil {
		return nil, err
	}

	// Prints the Notification URL
	// log.Printf("Xiaomi notification URL: %s", res2.NotificationUrl)

	log.Printf(
		"Xiaomi login diagnostic: code=%d result=%q description=%q desc=%q securityStatus=%d locationPresent=%t captchaPresent=%t",
		res2.Code,
		res2.Result,
		res2.Description,
		res2.Desc,
		res2.SecurityStatus,
		res2.Location != "",
		res2.CaptchaUrl != "",
	)

	log.Printf(
		"Xiaomi login fields: passTokenPresent=%t ssecurityPresent=%t userIDPresent=%t notificationUrlPresent=%t",
		res2.PassToken != "",
		len(res2.Ssecurity) > 0,
		res2.UserId != 0,
		res2.NotificationUrl != "",
	)

	c.passToken = res2.PassToken
	c.ssecurity = res2.Ssecurity
	c.userID = res2.UserId

	return &res2, nil
}

func (c *Client) serviceLogin3(location string) error {
	res, err := c.client.Get(location)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	for _, s := range res.Header["Set-Cookie"] {
		s, _, _ = strings.Cut(s, ";")
		if len(c.cookies) > 0 {
			c.cookies += "; "
		}
		c.cookies += s
	}

	return nil
}

func (c *Client) OAuth2(params, username, password string) (string, error) {
	res1, err := c.oauth2Authorize(params)
	if err != nil {
		return "", err
	}

	res2, err := c.serviceLogin2(res1, username, password)
	if err != nil {
		return "", err
	}

	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Timeout: time.Minute,
		Jar:     jar, // important to support cookies
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) == 2 {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}

	res, err := client.Get(res2.Location)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()

	location := res.Header.Get("Location")
	_, code, _ := strings.Cut(location, "=")

	return code, nil
}

func (c *Client) oauth2Authorize(params string) (*loginResponse1, error) {
	res, err := c.client.Get("https://account.xiaomi.com/oauth2/authorize?" + params)
	if err != nil {
		return nil, err
	}

	body, err := readLoginResponse(res)
	if err != nil {
		return nil, err
	}

	var json1 struct {
		Data struct {
			OauthLoginUrl string `json:"oauthLoginUrl"`
		} `json:"data"`
	}

	if err = json.Unmarshal(body, &json1); err != nil {
		return nil, err
	}

	res, err = c.client.Get(json1.Data.OauthLoginUrl)
	if err != nil {
		return nil, err
	}

	body, err = readLoginResponse(res)
	if err != nil {
		return nil, err
	}

	var res1 loginResponse1
	if err = json.Unmarshal(body, &res1); err != nil {
		return nil, err
	}

	return &res1, nil
}

func (c *Client) Request(baseURL, apiURL, params string, headers map[string]string) ([]byte, error) {
	form := url.Values{"data": {params}}

	nonce := GenNonce()
	signedNonce := GenSignedNonce(c.ssecurity, nonce)

	// 1. gen hash for data param
	form.Set("rc4_hash__", GenSignature64("POST", apiURL, form, signedNonce))

	// 2. encrypt data and hash params
	for _, v := range form {
		ciphertext, err := Crypt(signedNonce, []byte(v[0]))
		if err != nil {
			return nil, err
		}
		v[0] = base64.StdEncoding.EncodeToString(ciphertext)
	}

	// 3. add signature for encrypted data and hash params
	form.Set("signature", GenSignature64("POST", apiURL, form, signedNonce))

	// 4. add nonce
	form.Set("_nonce", base64.StdEncoding.EncodeToString(nonce))

	req, err := http.NewRequest("POST", baseURL+apiURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Cookie", c.cookies)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	for k, v := range headers {
		req.Header.Set(k, v)
	}

	res, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return nil, errors.New(res.Status)
	}

	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}

	ciphertext, err := base64.StdEncoding.DecodeString(string(body))
	if err != nil {
		return nil, err
	}

	plaintext, err := Crypt(signedNonce, ciphertext)
	if err != nil {
		return nil, err
	}

	var res1 struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Result  json.RawMessage `json:"result"`
	}
	if err = json.Unmarshal(plaintext, &res1); err != nil {
		return nil, err
	}

	if res1.Code != 0 {
		return nil, errors.New("xiaomi: " + res1.Message)
	}

	return res1.Result, nil
}

func (c *Client) LoginWithToken(token string) error {
	userID, passToken, _ := strings.Cut(token, ":")

	req, err := http.NewRequest("GET", "https://account.xiaomi.com/pass/serviceLogin?_json=true&sid="+c.sid, nil)
	if err != nil {
		return err
	}

	req.Header.Set("Cookie", fmt.Sprintf("userId=%s; passToken=%s", userID, passToken))

	res, err := c.client.Do(req)
	if err != nil {
		return err
	}

	body, err := readLoginResponse(res)
	if err != nil {
		return err
	}

	var res2 loginResponse2
	if err = json.Unmarshal(body, &res2); err != nil {
		return err
	}

	c.passToken = res2.PassToken
	c.ssecurity = res2.Ssecurity
	c.userID = res2.UserId

	return c.serviceLogin3(res2.Location)
}

func (c *Client) Token() string {
	return fmt.Sprintf("%d:%s", c.userID, c.passToken)
}

const loginPrefix = "&&&START&&&"

func readLoginResponse(res *http.Response) ([]byte, error) {
	defer res.Body.Close()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}

	if !bytes.HasPrefix(body, []byte(loginPrefix)) {
		return nil, errors.New("xiaomi: wrong loginPrefix")
	}

	return body[len(loginPrefix):], nil
}

func GenNonce() []byte {
	ts := time.Now().Unix() / 60

	nonce := make([]byte, 12)
	_, _ = rand.Read(nonce[:8])
	binary.BigEndian.PutUint32(nonce[8:], uint32(ts))
	return nonce
}

func GenSignedNonce(ssecurity, nonce []byte) []byte {
	hasher := sha256.New()
	hasher.Write(ssecurity)
	hasher.Write(nonce)
	return hasher.Sum(nil)
}

func Crypt(key, plaintext []byte) ([]byte, error) {
	cipher, err := rc4.NewCipher(key)
	if err != nil {
		return nil, err
	}

	tmp := make([]byte, 1024)
	cipher.XORKeyStream(tmp, tmp)

	ciphertext := make([]byte, len(plaintext))
	cipher.XORKeyStream(ciphertext, plaintext)

	return ciphertext, nil
}

func GenSignature64(method, path string, values url.Values, signedNonce []byte) string {
	s := method + "&" + path + "&data=" + values.Get("data")
	if values.Has("rc4_hash__") {
		s += "&rc4_hash__=" + values.Get("rc4_hash__")
	}
	s += "&" + base64.StdEncoding.EncodeToString(signedNonce)

	hasher := sha1.New()
	hasher.Write([]byte(s))
	signature := hasher.Sum(nil)

	return base64.StdEncoding.EncodeToString(signature)
}
