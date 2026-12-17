package camoufoxnative

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const loginPageSnapshotExpression = `JSON.stringify({
  url: location.href,
  body: document.body?.innerText || '',
  ready: location.hostname === 'aistudio.google.com' && Boolean(document.querySelector('ms-prompt-box textarea'))
})`

const loginChoiceSelector = `button, [role="button"], [role="link"], [role="option"], [role="radio"], [role="menuitem"], a, li, [tabindex], [data-challengeid], [data-challengetype]`

// Only explicit deferral controls are safe to choose on optional login setup pages.
const optionalLoginSkipPattern = `^(not now|skip|skip for now|maybe later|do this later|do it later|no thanks|以后再说|稍后再说|以后再提醒|稍后提醒我|暂不|暂不设置|暂时跳过|跳过|不用了|稍后)$`

const loginQueryHelpers = `
  const deepQuery = (selector) => {
    const matches = [];
    const visit = root => {
      matches.push(...root.querySelectorAll(selector));
      for (const element of root.querySelectorAll('*')) {
        if (element.shadowRoot) visit(element.shadowRoot);
      }
    };
    visit(document);
    return matches;
  };
  const visible = element => element.checkVisibility({visibilityProperty: true});
`

const loginChoiceTargetFunction = `(selector, pattern) => {` + loginQueryHelpers + `
  const expression = new RegExp(pattern, 'i');
  const actionable = 'button, [role="button"], [role="link"], [role="option"], [role="radio"], [role="menuitem"], a, [tabindex], [data-challengeid], [data-challengetype]';
  const parentAcrossShadow = element => element.parentElement || element.getRootNode()?.host || null;
  const labelsOf = element => [element.innerText, element.textContent, element.getAttribute('aria-label')].filter(Boolean).map(value => value.replace(/\s+/g, ' ').trim());
  const matched = deepQuery(selector).filter(element => visible(element) && !element.matches(':disabled, [aria-disabled="true"]') && labelsOf(element).some(label => expression.test(label)));
  const labelLength = element => Math.min(...labelsOf(element).filter(label => expression.test(label)).map(label => label.length));
  matched.sort((left, right) => labelLength(left) - labelLength(right));
  for (const element of matched) {
    let target = element;
    for (let parent = element; parent; parent = parentAcrossShadow(parent)) {
      if (parent.matches?.(actionable)) {
        target = parent;
        break;
      }
    }
    if (!visible(target) || target.matches(':disabled, [aria-disabled="true"]') || target.closest('[aria-disabled="true"]')) continue;
    target.scrollIntoView({block: 'center', inline: 'center'});
    const box = target.getBoundingClientRect();
    if (box.width > 0 && box.height > 0) return JSON.stringify({x: Math.round(box.left + box.width / 2), y: Math.round(box.top + box.height / 2)});
  }
  return '';
}`

type loginPageSnapshot struct {
	URL   string `json:"url"`
	Body  string `json:"body"`
	Ready bool   `json:"ready"`
}

func (session *loginSession) autoLogin(ctx context.Context, credentials LoginCredentials) error {
	if strings.TrimSpace(credentials.Email) == "" || strings.TrimSpace(credentials.Password) == "" {
		return errors.New("自动登录需要邮箱和密码")
	}
	for {
		// Give Google time to replace the submitted form before inspecting it again.
		if err := waitContext(ctx, 800*time.Millisecond); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		encoded, err := session.client.evaluateString(ctx, session.contextID, loginPageSnapshotExpression)
		if err != nil {
			if !retryablePageEvaluation(err) {
				return fmt.Errorf("检查 Google 登录页面: %w", err)
			}
			if err := waitContext(ctx, 300*time.Millisecond); err != nil {
				return err
			}
			continue
		}
		var page loginPageSnapshot
		if err := json.Unmarshal([]byte(encoded), &page); err != nil {
			return errors.New("读取 Google 登录页面失败")
		}
		if page.Ready {
			if _, err := dismissKnownOverlays(ctx, session.client, session.contextID); err != nil && !retryablePageEvaluation(err) {
				return err
			}
			return nil
		}
		parsed, err := url.Parse(page.URL)
		if err != nil || optionalLoginSkipForURL(page.URL) == "" {
			continue
		}
		body := strings.ToLower(page.Body)
		switch {
		case containsAny(body, "wrong password", "incorrect password", "密码错误", "密码不正确",
			"couldn't find your google account", "找不到您的 google 账号", "找不到此 google 帐号",
			"wrong code", "incorrect code", "验证码不正确", "验证码有误"):
			return errors.New("Google 拒绝了已保存的账号凭据")
		case containsAny(strings.ToLower(page.URL), "challenge/recaptcha") ||
			containsAny(body, "not a robot", "证明您不是自动程序", "unusual traffic", "异常流量"):
			return errors.New("Google 要求人机验证，已停止自动登录")
		case containsAny(body, "we couldn't verify it's you", "we couldn’t verify it’s you", "无法验证您的身份") ||
			containsAny(strings.ToLower(page.URL), "signin/rejected"):
			return errors.New("Google 要求额外安全验证，已停止自动登录")
		}

		if clicked, err := session.clickLoginText(ctx, optionalLoginSkipForURL(page.URL)); err != nil {
			return err
		} else if clicked {
			continue
		}
		if parsed.Hostname() == "myaccount.google.com" {
			// Google sends optional selfie, passkey and recovery setup here after 2FA.
			// Keep waiting if the page has no explicit deferral control yet.
			continue
		}

		if parsed.Hostname() == "aistudio.google.com" {
			if _, err := dismissKnownOverlays(ctx, session.client, session.contextID); err != nil && !retryablePageEvaluation(err) {
				return err
			}
			if _, err := session.clickLoginText(ctx, `^(i accept|i agree|get started|我同意|开始使用|接受|sign in|登录)$`); err != nil {
				return err
			}
			continue
		}

		if clicked, err := session.clickLoginAccount(ctx, credentials.Email); err != nil {
			return err
		} else if clicked {
			continue
		}

		if strings.Contains(strings.ToLower(page.URL), "confirmidentifier") {
			if clicked, err := session.clickLoginText(ctx, `^(next|下一步|continue|继续)$`); err != nil {
				return err
			} else if clicked {
				continue
			}
		}

		if filled, err := session.fillLoginInput(ctx, `input#identifierId, input[name="identifier"]`, credentials.Email); err != nil {
			return err
		} else if filled {
			if err := session.submitLoginInput(ctx, `#identifierNext button, #identifierNext, button[type="submit"]`); err != nil {
				return err
			}
			continue
		}

		if filled, err := session.fillLoginInput(ctx, `input[type="password"], input[name="Passwd"]`, credentials.Password); err != nil {
			return err
		} else if filled {
			if err := session.submitLoginInput(ctx, `#passwordNext button, #passwordNext, button[type="submit"]`); err != nil {
				return err
			}
			continue
		}

		if containsAny(body, "confirm your recovery email", "确认您的辅助邮箱") {
			if strings.TrimSpace(credentials.RecoveryEmail) == "" {
				return errors.New("Google 要求辅助邮箱验证，但账号未提供辅助邮箱")
			}
			if filled, err := session.fillLoginInput(ctx,
				`input#knowledge-preregistered-email-response, input[name="knowledgePreregisteredEmailResponse"], input[type="email"]`,
				credentials.RecoveryEmail); err != nil {
				return err
			} else if filled {
				if err := session.submitLoginInput(ctx, `#next button, #next, button[type="submit"]`); err != nil {
					return err
				}
				continue
			}
		}

		if filled, err := session.fillLoginInput(ctx, `input#totpPin, input[name="totpPin"]`, ""); err != nil {
			return err
		} else if filled {
			if strings.TrimSpace(credentials.TOTPSecret) == "" {
				return errors.New("Google 要求两步验证，但账号未提供 TOTP 密钥")
			}
			code, err := freshTOTP(ctx, credentials.TOTPSecret)
			if err != nil {
				return err
			}
			if code == "" {
				return errors.New("账号提供的 TOTP 密钥格式无效")
			}
			if _, err := session.fillLoginInput(ctx, `input#totpPin, input[name="totpPin"], input[type="tel"]`, code); err != nil {
				return err
			}
			if err := session.submitLoginInput(ctx, `#totpNext button, #totpNext, button[type="submit"]`); err != nil {
				return err
			}
			continue
		}

		if strings.Contains(strings.ToLower(page.URL), "/challenge/selection") {
			_ = captureLoginErrorScreenshot(ctx, session.client, session.contextID)
			pattern := preferredVerificationOption(body, strings.TrimSpace(credentials.TOTPSecret) != "")
			if pattern == "" {
				return errors.New("Google 显示了当前账号未提供的验证方式，已停止登录")
			}
			clicked, err := session.clickLoginText(ctx, pattern)
			if err != nil {
				return err
			}
			if !clicked {
				return errors.New("Google 的 TOTP 验证选项无法自动选择")
			}
			continue
		}
		if containsAny(body, "google authenticator", "身份验证器") && strings.TrimSpace(credentials.TOTPSecret) != "" {
			if clicked, err := session.clickLoginText(ctx, `google authenticator|身份验证器`); err != nil {
				return err
			} else if clicked {
				continue
			}
		}
		if containsAny(body, "try another way", "试试其他方式", "尝试其他方式") {
			if clicked, err := session.clickLoginText(ctx, `^(try another way|试试其他方式|尝试其他方式)$`); err != nil {
				return err
			} else if clicked {
				continue
			}
		}
		if containsAny(body, "verify it's you", "验证您的身份") {
			if clicked, err := session.clickLoginText(ctx, `^(verify it's you|验证您的身份)$`); err != nil {
				return err
			} else if clicked {
				continue
			}
		}

		if clicked, err := session.clickLoginText(ctx, `^(use another account|使用其他账号|使用其他帐号)$`); err != nil {
			return err
		} else if clicked {
			continue
		}
		if err := waitContext(ctx, 350*time.Millisecond); err != nil {
			return err
		}
	}
}

func optionalLoginSkipForURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil {
		return ""
	}
	switch parsed.Hostname() {
	case "accounts.google.com", "myaccount.google.com", "aistudio.google.com":
		return optionalLoginSkipPattern
	default:
		return ""
	}
}

func preferredVerificationOption(body string, hasTOTP bool) string {
	body = strings.ToLower(body)
	if hasTOTP && containsAny(body, "google authenticator", "身份验证器") {
		return `authenticator|身份验证器`
	}
	if containsAny(body, "try another way", "试试其他方式", "尝试其他方式") {
		return `^(try another way|试试其他方式|尝试其他方式)$`
	}
	return ""
}

func (session *loginSession) fillLoginInput(ctx context.Context, selector, value string) (bool, error) {
	result, err := session.client.callFunction(ctx, session.contextID, `(selector, value) => {`+loginQueryHelpers+`
  const input = deepQuery(selector).find(item => visible(item));
  if (!input || input.disabled || input.readOnly) return false;
  input.focus();
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
  setter.call(input, value);
  input.dispatchEvent(new InputEvent('input', {bubbles: true, inputType: 'insertText', data: value}));
  input.dispatchEvent(new Event('change', {bubbles: true}));
  return true;
}`, selector, value)
	if err != nil {
		if retryablePageEvaluation(err) {
			return false, nil
		}
		return false, fmt.Errorf("填写 Google 登录信息: %w", err)
	}
	return result["value"] == true, nil
}

func (session *loginSession) submitLoginInput(ctx context.Context, selectors string) error {
	clicked, err := session.clickLoginSelector(ctx, selectors, `^(next|下一步|continue|继续|verify|验证)$`)
	if err != nil {
		return fmt.Errorf("提交 Google 登录表单: %w", err)
	}
	if clicked {
		return waitContext(ctx, 1800*time.Millisecond)
	}
	_, err = session.client.command(ctx, "input.performActions", map[string]any{
		"context": session.contextID,
		"actions": []map[string]any{{
			"type": "key", "id": "keyboard",
			"actions": []map[string]any{{"type": "keyDown", "value": "\uE007"}, {"type": "keyUp", "value": "\uE007"}},
		}},
	})
	if err != nil && !retryablePageEvaluation(err) {
		return fmt.Errorf("提交 Google 登录表单: %w", err)
	}
	return waitContext(ctx, 1800*time.Millisecond)
}

func (session *loginSession) clickLoginText(ctx context.Context, pattern string) (bool, error) {
	return session.clickLoginSelector(ctx, loginChoiceSelector, pattern)
}

func (session *loginSession) clickLoginSelector(ctx context.Context, selector, pattern string) (bool, error) {
	located, err := session.client.callFunctionString(ctx, session.contextID, loginChoiceTargetFunction, selector, pattern)
	if err != nil && retryablePageEvaluation(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("操作 Google 登录选项: %w", err)
	}
	if located == "" {
		return false, nil
	}
	var target struct {
		X int `json:"x"`
		Y int `json:"y"`
	}
	if err := json.Unmarshal([]byte(located), &target); err != nil {
		return false, fmt.Errorf("解析 Google 登录选项位置: %w", err)
	}
	_, err = session.client.command(ctx, "input.performActions", map[string]any{
		"context": session.contextID,
		"actions": []map[string]any{{
			"type": "pointer", "id": "mouse", "parameters": map[string]any{"pointerType": "mouse"},
			"actions": []map[string]any{{"type": "pointerMove", "x": target.X, "y": target.Y, "duration": 120}, {"type": "pointerDown", "button": 0}, {"type": "pause", "duration": 60}, {"type": "pointerUp", "button": 0}},
		}},
	})
	if err != nil {
		return false, fmt.Errorf("点击 Google 登录选项: %w", err)
	}
	if err := waitContext(ctx, 1200*time.Millisecond); err != nil {
		return false, err
	}
	return true, nil
}

func (session *loginSession) clickLoginAccount(ctx context.Context, email string) (bool, error) {
	encoded, _ := json.Marshal(strings.ToLower(strings.TrimSpace(email)))
	expression := fmt.Sprintf(`(function() {`+loginQueryHelpers+` return deepQuery('[data-identifier], [data-email]').find(item =>
  visible(item) &&
  [item.getAttribute('data-identifier'), item.getAttribute('data-email')].some(value => (value || '').toLowerCase() === %s)); })()`, encoded)
	err := session.click(ctx, session.contextID, expression)
	if errors.Is(err, errElementMissing) {
		return false, nil
	}
	if err != nil && retryablePageEvaluation(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("选择 Google 账号: %w", err)
	}
	return true, waitContext(ctx, 1200*time.Millisecond)
}

func freshTOTP(ctx context.Context, secret string) (string, error) {
	remaining := 30 - time.Now().Unix()%30
	if remaining <= 3 {
		if err := waitContext(ctx, time.Duration(remaining+1)*time.Second); err != nil {
			return "", err
		}
	}
	return totpAt(secret, time.Now()), nil
}

func totpAt(secret string, now time.Time) string {
	secret = strings.ToUpper(strings.NewReplacer(" ", "", "-", "", "=", "").Replace(strings.TrimSpace(secret)))
	for _, character := range secret {
		if character < 'A' || character > 'Z' {
			if character < '2' || character > '7' {
				return ""
			}
		}
	}
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil || len(key) == 0 {
		return ""
	}
	var message [8]byte
	binary.BigEndian.PutUint64(message[:], uint64(now.Unix()/30))
	mac := hmac.New(sha1.New, key)
	_, _ = mac.Write(message[:])
	digest := mac.Sum(nil)
	index := digest[len(digest)-1] & 0x0f
	value := (uint32(digest[index])&0x7f)<<24 |
		(uint32(digest[index+1])&0xff)<<16 |
		(uint32(digest[index+2])&0xff)<<8 |
		(uint32(digest[index+3]) & 0xff)
	return fmt.Sprintf("%06d", value%1_000_000)
}

func containsAny(value string, candidates ...string) bool {
	for _, candidate := range candidates {
		if strings.Contains(value, strings.ToLower(candidate)) {
			return true
		}
	}
	return false
}
