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
	"strconv"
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

		log.Printf(
			"Xiaomi 2FA page: status=%s finalURL=%s",
			res.Status,
			res.Request.URL.String(),
		)

		parsed, err := url.Parse(res2.NotificationUrl)
		if err != nil {
			return err
		}

		context := parsed.Query().Get("context")
		if context == "" {
			return errors.New("xiaomi: 2FA notification URL has no context")
		}

		log.Printf("Xiaomi 2FA context obtained")

		listURL := "https://account.xiaomi.com/identity/list?sid=" +
			url.QueryEscape(c.sid) +
			"&context=" + url.QueryEscape(context) +
			"&_locale=en_US"

		listReq, err := http.NewRequest("GET", listURL, nil)
		if err != nil {
			return err
		}

		listRes, err := c.client.Do(listReq)
		if err != nil {
			return err
		}
		defer listRes.Body.Close()

		listBody, err := io.ReadAll(listRes.Body)
		if err != nil {
			return err
		}

		log.Printf(
			"Xiaomi 2FA identity/list: status=%s bodyBytes=%d",
			listRes.Status,
			len(listBody),
		)

		var identity struct {
			Code         int    `json:"code"`
			Flag         int    `json:"flag"`
			Option       int    `json:"option"`
			Options      []int  `json:"options"`
			Version      string `json:"version"`
			ExternalID   string `json:"externalId"`
			RetrieveType string `json:"retrieveType"`
			DirectVerify bool   `json:"directVerify"`
		}

		if err := json.Unmarshal(
			bytes.TrimPrefix(listBody, []byte(loginPrefix)),
			&identity,
		); err != nil {
			return fmt.Errorf("xiaomi: parse identity/list: %w", err)
		}

		log.Printf(
			"Xiaomi 2FA method: code=%d option=%d directVerify=%t retrieveType=%q",
			identity.Code,
			identity.Option,
			identity.DirectVerify,
			identity.RetrieveType,
		)

		if identity.Option != 8 {
			return fmt.Errorf(
				"xiaomi: unsupported 2FA method option=%d",
				identity.Option,
			)
		}

		// Request an email verification code.
		sendURL := "https://account.xiaomi.com/identity/auth/sendEmailTicket"

		sendParams := url.Values{
			"_dc":     {fmt.Sprintf("%d", time.Now().UnixMilli())},
			"sid":     {c.sid},
			"context": {context},
			"mask":    {"0"},
			"_locale": {"en_US"},
		}

		sendData := url.Values{
			"retry": {"0"},
			"icode": {""},
			"_json": {"true"},
			"ick":   {c.cookiesValue("ick")},
		}

		sendReq, err := http.NewRequest(
			"POST",
			sendURL+"?"+sendParams.Encode(),
			strings.NewReader(sendData.Encode()),
		)
		if err != nil {
			return err
		}

		sendReq.Header.Set(
			"Content-Type",
			"application/x-www-form-urlencoded",
		)

		sendRes, err := c.client.Do(sendReq)
		if err != nil {
			return err
		}
		defer sendRes.Body.Close()

		sendBody, err := io.ReadAll(sendRes.Body)
		if err != nil {
			return err
		}

		log.Printf(
			"Xiaomi 2FA sendEmailTicket: status=%s body=%s",
			sendRes.Status,
			string(sendBody),
		)

		if sendRes.StatusCode != http.StatusOK {
			return fmt.Errorf(
				"xiaomi: sendEmailTicket failed: %s",
				sendRes.Status,
			)
		}

		fmt.Print("Xiaomi 2FA email code: ")
		var code string
		if _, err := fmt.Scanln(&code); err != nil {
			return err
		}

		// Verify the email code.
		verifyParams := url.Values{
			"_dc": {fmt.Sprintf("%d", time.Now().UnixMilli())},
		}

		verifyData := url.Values{
			"_flag":  {"8"},
			"ticket": {code},
			"trust":  {"false"},
			"_json":  {"true"},
		}

		verifyReq, err := http.NewRequest(
			"POST",
			"https://account.xiaomi.com/identity/auth/verifyEmail?"+
				verifyParams.Encode(),
			strings.NewReader(verifyData.Encode()),
		)
		if err != nil {
			return err
		}

		verifyReq.Header.Set(
			"Content-Type",
			"application/x-www-form-urlencoded",
		)

		verifyRes, err := c.client.Do(verifyReq)
		if err != nil {
			return err
		}
		defer verifyRes.Body.Close()

		verifyBody, err := io.ReadAll(verifyRes.Body)
		if err != nil {
			return err
		}

		log.Printf(
			"Xiaomi 2FA verifyEmail: status=%s bodyBytes=%d",
			verifyRes.Status,
			len(verifyBody),
		)

		if verifyRes.StatusCode != http.StatusOK {
			return fmt.Errorf(
				"xiaomi: verifyEmail failed: %s",
				verifyRes.Status,
			)
		}

		// Xiaomi may return the next authentication URL directly
		// from verifyEmail. Prefer that over result/check.
		var verifyJSON struct {
			Code     int    `json:"code"`
			Location string `json:"location"`
			Result   struct {
				Location string `json:"location"`
			} `json:"result"`
		}

		endURL := ""

		body := bytes.TrimPrefix(
			verifyBody,
			[]byte(loginPrefix),
		)

		if err := json.Unmarshal(body, &verifyJSON); err == nil {
			endURL = verifyJSON.Location
			if endURL == "" {
				endURL = verifyJSON.Result.Location
			}

			log.Printf(
				"Xiaomi 2FA verifyEmail JSON: code=%d locationPresent=%t",
				verifyJSON.Code,
				endURL != "",
			)
		} else {
			log.Printf(
				"Xiaomi 2FA verifyEmail response is not JSON: %v",
				err,
			)
		}

		// If verifyEmail did not return the finish URL, ask
		// result/check for it. Do not follow redirects here.
		if endURL == "" {
			checkURL := "https://account.xiaomi.com/identity/result/check?" +
				url.Values{
					"sid":     {c.sid},
					"context": {context},
					"_locale": {"en_US"},
				}.Encode()

			checkReq, err := http.NewRequest("GET", checkURL, nil)
			if err != nil {
				return err
			}

			checkReq.Header.Set(
				"User-Agent",
				"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) "+
					"AppleWebKit/605.1.15 (KHTML, like Gecko) "+
					"Version/18.6 Safari/605.1.15",
			)

			checkRes, err := c.client.Do(checkReq)
			if err != nil {
				return err
			}
			defer checkRes.Body.Close()

			checkBody, err := io.ReadAll(checkRes.Body)
			if err != nil {
				return err
			}

			log.Printf(
				"Xiaomi 2FA result/check: status=%s location=%q bodyBytes=%d",
				checkRes.Status,
				checkRes.Header.Get("Location"),
				len(checkBody),
			)

			endURL = checkRes.Header.Get("Location")

			if endURL == "" {
				var checkJSON struct {
					Code     int    `json:"code"`
					Location string `json:"location"`
					Result   struct {
						Location string `json:"location"`
					} `json:"result"`
				}

				body := bytes.TrimPrefix(
					checkBody,
					[]byte(loginPrefix),
				)

				if err := json.Unmarshal(body, &checkJSON); err == nil {
					endURL = checkJSON.Location
					if endURL == "" {
						endURL = checkJSON.Result.Location
					}
				}
			}
		}

		if endURL == "" {
			return errors.New(
				"xiaomi: result/check returned no finish URL",
			)
		}

		log.Printf(
			"Xiaomi 2FA finish URL: %s",
			endURL,
		)

		// Follow the authentication redirects manually.
		//
		// The normal HTTP client follows redirects automatically, which
		// hides the intermediate serviceLoginAuth2/end response. That
		// response contains Extension-Pragma and the STS Location that
		// we need.
		noRedirectClient := *c.client
		noRedirectClient.CheckRedirect = func(
			req *http.Request,
			via []*http.Request,
		) error {
			return http.ErrUseLastResponse
		}

		endReq, err := http.NewRequest("GET", endURL, nil)
		if err != nil {
			return err
		}

		endRes, err := noRedirectClient.Do(endReq)
		if err != nil {
			return err
		}
		defer endRes.Body.Close()

		endBody, err := io.ReadAll(endRes.Body)
		if err != nil {
			return err
		}

		log.Printf(
			"Xiaomi 2FA result/check: status=%s location=%q bodyBytes=%d",
			endRes.Status,
			endRes.Header.Get("Location"),
			len(endBody),
		)

		// result/check should redirect to serviceLoginAuth2/end.
		authEndURL := endRes.Header.Get("Location")
		if authEndURL == "" {
			return errors.New(
				"xiaomi: result/check returned no Auth2/end Location",
			)
		}

		log.Printf(
			"Xiaomi 2FA Auth2/end URL: %s",
			authEndURL,
		)

		authEndReq, err := http.NewRequest("GET", authEndURL, nil)
		if err != nil {
			return err
		}

		authEndRes, err := noRedirectClient.Do(authEndReq)
		if err != nil {
			return err
		}
		defer authEndRes.Body.Close()

		authEndBody, err := io.ReadAll(authEndRes.Body)
		if err != nil {
			return err
		}

		log.Printf(
			"Xiaomi 2FA Auth2/end: status=%s location=%q bodyBytes=%d",
			authEndRes.Status,
			authEndRes.Header.Get("Location"),
			len(authEndBody),
		)

		pragma := authEndRes.Header.Get("Extension-Pragma")
		if pragma == "" {
			return errors.New(
				"xiaomi: Auth2/end missing Extension-Pragma",
			)
		}

		var pragmaData struct {
			Nonce     any    `json:"nonce"`
			Ssecurity string `json:"ssecurity"`
			Psecurity string `json:"psecurity"`
		}

		if err := json.Unmarshal([]byte(pragma), &pragmaData); err != nil {
			return fmt.Errorf(
				"xiaomi: parse Extension-Pragma: %w",
				err,
			)
		}

		if pragmaData.Ssecurity == "" {
			return errors.New(
				"xiaomi: Auth2/end returned no ssecurity",
			)
		}

		decodedSsecurity, err := base64.StdEncoding.DecodeString(
			pragmaData.Ssecurity,
		)
		if err != nil {
			return fmt.Errorf(
				"xiaomi: decode ssecurity: %w",
				err,
			)
		}

		c.ssecurity = decodedSsecurity

		stsURL := authEndRes.Header.Get("Location")
		if stsURL == "" {
			return errors.New(
				"xiaomi: Auth2/end returned no STS location",
			)
		}

		log.Printf(
			"Xiaomi 2FA STS URL obtained",
		)

		stsRes, err := c.client.Get(stsURL)
		if err != nil {
			return err
		}
		defer stsRes.Body.Close()

		stsBody, err := io.ReadAll(stsRes.Body)
		if err != nil {
			return err
		}

		log.Printf(
			"Xiaomi STS: status=%s body=%q",
			stsRes.Status,
			string(stsBody),
		)

		serviceToken := c.cookiesValue("serviceToken")
		if serviceToken == "" {
			return errors.New(
				"xiaomi: STS did not produce serviceToken",
			)
		}

		userID := c.cookiesValue("userId")
		cUserID := c.cookiesValue("cUserId")

		if userID != "" {
			if id, err := strconv.ParseInt(userID, 10, 64); err == nil {
				c.userID = id
			}
		}

		if passToken := c.cookiesValue("passToken"); passToken != "" {
			c.passToken = passToken
		}

		c.cookies = "userId=" + userID +
			"; cUserId=" + cUserID +
			"; serviceToken=" + serviceToken

		log.Printf(
			"Xiaomi 2FA complete: userID=%d ssecurityPresent=%t serviceTokenPresent=%t",
			c.userID,
			len(c.ssecurity) > 0,
			serviceToken != "",
		)

		return nil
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

func (c *Client) cookiesValue(name string) string {
	// First check the explicit auth-cookie string.
	for _, cookie := range strings.Split(c.cookies, ";") {
		cookie = strings.TrimSpace(cookie)

		key, value, ok := strings.Cut(cookie, "=")
		if ok && key == name {
			return value
		}
	}

	// Then check the HTTP cookie jar used by the 2FA flow.
	for _, rawURL := range []string{
		"https://account.xiaomi.com/",
		"https://sts.api.io.mi.com/",
		"https://api.io.mi.com/",
		"https://us.api.io.mi.com/",
	} {
		u, err := url.Parse(rawURL)
		if err != nil {
			continue
		}

		for _, cookie := range c.client.Jar.Cookies(u) {
			if cookie.Name == name {
				return cookie.Value
			}
		}
	}

	return ""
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
