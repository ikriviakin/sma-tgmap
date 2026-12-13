package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gotd/contrib/middleware/floodwait"
	"github.com/gotd/contrib/middleware/ratelimit"
	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/skip2/go-qrcode"
	"golang.org/x/net/proxy"
	"golang.org/x/term"
	"golang.org/x/time/rate"
)

// Не чаще одного запроса к API в эту паузу — бережём аккаунт.
const requestInterval = 700 * time.Millisecond

type loginMode int

const (
	requireSession loginMode = iota // сессия должна уже быть (crawl)
	loginQR                         // вход по QR-коду
	loginCode                       // вход по коду из Telegram
)

// withTelegram подключается, при необходимости логинится и вызывает fn.
func withTelegram(ctx context.Context, cfg Config, mode loginMode, fn func(ctx context.Context, api *tg.Client) error) error {
	if err := cfg.checkTelegram(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(cfg.SessionPath), 0o700); err != nil {
		return err
	}

	// FloodWait: Telegram просит подождать — ждём сколько сказано и повторяем запрос.
	waiter := floodwait.NewWaiter().WithCallback(func(ctx context.Context, wait floodwait.FloodWait) {
		log.Printf("FloodWait: Telegram просит подождать %s", wait.Duration)
	})

	// Диспетчер обновлений нужен для QR-входа: Telegram присылает UpdateLoginToken после сканирования.
	dispatcher := tg.NewUpdateDispatcher()
	loggedIn := qrlogin.OnLoginToken(dispatcher)

	opts := telegram.Options{
		UpdateHandler:  dispatcher,
		SessionStorage: &session.FileStorage{Path: cfg.SessionPath},
		Middlewares: []telegram.Middleware{
			waiter,
			ratelimit.New(rate.Every(requestInterval), 1),
		},
	}
	if cfg.Proxy != "" {
		u, err := url.Parse(cfg.Proxy)
		if err != nil {
			return fmt.Errorf("TG_PROXY: %w", err)
		}
		d, err := proxy.FromURL(u, proxy.Direct)
		if err != nil {
			return fmt.Errorf("TG_PROXY: %w", err)
		}
		cd, ok := d.(proxy.ContextDialer)
		if !ok {
			return errors.New("TG_PROXY: прокси не поддерживает контекст")
		}
		opts.Resolver = dcs.Plain(dcs.PlainOptions{Dial: cd.DialContext})
		log.Printf("Подключаюсь к Telegram через прокси %s ...", u.Host)
	} else {
		log.Printf("Подключаюсь к Telegram напрямую (если зависло — задай TG_PROXY) ...")
	}
	client := telegram.NewClient(cfg.AppID, cfg.AppHash, opts)

	return waiter.Run(ctx, func(ctx context.Context) error {
		return client.Run(ctx, func(ctx context.Context) error {
			log.Printf("Соединение установлено")
			if err := ensureAuth(ctx, client, cfg, mode, loggedIn); err != nil {
				return fmt.Errorf("авторизация: %w", err)
			}
			return fn(ctx, client.API())
		})
	})
}

func ensureAuth(ctx context.Context, client *telegram.Client, cfg Config, mode loginMode, loggedIn qrlogin.LoggedIn) error {
	st, err := client.Auth().Status(ctx)
	if err != nil {
		return err
	}
	if st.Authorized {
		return nil
	}
	switch mode {
	case loginQR:
		return qrAuth(ctx, client, cfg, loggedIn)
	case loginCode:
		return client.Auth().IfNecessary(ctx, auth.NewFlow(termAuth{phone: cfg.Phone}, auth.SendCodeOptions{}))
	default:
		return errors.New("нет сессии — сначала выполни: crawler login")
	}
}

// qrAuth — вход как в Telegram Desktop: QR сканируется телефоном, код не нужен.
func qrAuth(ctx context.Context, client *telegram.Client, cfg Config, loggedIn qrlogin.LoggedIn) error {
	pngPath := filepath.Join(filepath.Dir(cfg.SessionPath), "login-qr.png")
	defer os.Remove(pngPath)

	show := func(ctx context.Context, token qrlogin.Token) error {
		q, err := qrcode.New(token.URL(), qrcode.Medium)
		if err != nil {
			return err
		}
		fmt.Println()
		fmt.Println(q.ToSmallString(false))
		if err := q.WriteFile(320, pngPath); err == nil {
			abs, _ := filepath.Abs(pngPath)
			log.Printf("Тот же QR картинкой: %s", abs)
		}
		log.Printf("Телефон: Telegram → Настройки → Устройства → Подключить устройство → наведи камеру на QR.")
		log.Printf("QR действует до %s, потом обновится сам.", token.Expires().Local().Format("15:04:05"))
		return nil
	}

	_, err := client.QR().Auth(ctx, loggedIn, show)
	if tgerr.Is(err, "SESSION_PASSWORD_NEEDED") {
		pwd, perr := termAuth{}.Password(ctx)
		if perr != nil {
			return perr
		}
		_, err = client.Auth().Password(ctx, pwd)
	}
	return err
}

// termAuth — логин через терминал: телефон, код, пароль 2FA.
type termAuth struct{ phone string }

var stdin = bufio.NewReader(os.Stdin)

func prompt(label string) (string, error) {
	fmt.Print(label)
	s, err := stdin.ReadString('\n')
	return strings.TrimSpace(s), err
}

func (a termAuth) Phone(context.Context) (string, error) {
	if a.phone != "" {
		return a.phone, nil
	}
	return prompt("Номер телефона (+7...): ")
}

func (termAuth) Code(_ context.Context, sent *tg.AuthSentCode) (string, error) {
	switch t := sent.Type.(type) {
	case *tg.AuthSentCodeTypeApp:
		log.Printf("Код отправлен в приложение Telegram: чат «Telegram» (с синей галочкой) на другом устройстве, длина %d", t.Length)
	case *tg.AuthSentCodeTypeSMS:
		log.Printf("Код отправлен по SMS, длина %d", t.Length)
	case *tg.AuthSentCodeTypeCall:
		log.Printf("Код продиктуют звонком, длина %d", t.Length)
	case *tg.AuthSentCodeTypeFlashCall:
		log.Printf("Код — последние цифры номера входящего звонка")
	case *tg.AuthSentCodeTypeMissedCall:
		log.Printf("Код — последние %d цифр номера пропущенного звонка (префикс %s)", t.Length, t.Prefix)
	case *tg.AuthSentCodeTypeEmailCode:
		log.Printf("Код отправлен на почту %s, длина %d", t.EmailPattern, t.Length)
	case *tg.AuthSentCodeTypeFragmentSMS:
		log.Printf("Код пришёл на fragment.com (анонимный номер): %s", t.URL)
	case *tg.AuthSentCodeTypeSetUpEmailRequired:
		log.Printf("Telegram требует привязать почту для входа — это не поддерживается краулером, войди через другой аккаунт или привяжи почту в настройках")
	default:
		log.Printf("Код отправлен способом %T", sent.Type)
	}
	if next, ok := sent.GetNextType(); ok {
		log.Printf("Если код не придёт — следующий способ: %T (через %d с)", next, sent.Timeout)
	}
	return prompt("Код из Telegram: ")
}

func (termAuth) Password(context.Context) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return prompt("Пароль 2FA: ")
	}
	fmt.Print("Пароль 2FA (ввод скрыт): ")
	b, err := term.ReadPassword(fd)
	fmt.Println()
	return strings.TrimSpace(string(b)), err
}

func (termAuth) AcceptTermsOfService(_ context.Context, tos tg.HelpTermsOfService) error {
	return &auth.SignUpRequired{TermsOfService: tos}
}

func (termAuth) SignUp(context.Context) (auth.UserInfo, error) {
	return auth.UserInfo{}, errors.New("номер не зарегистрирован в Telegram")
}

func runLogin(ctx context.Context, cfg Config, args []string) error {
	fs := flag.NewFlagSet("login", flag.ExitOnError)
	byCode := fs.Bool("code", false, "входить по коду из Telegram вместо QR")
	_ = fs.Parse(args)
	mode := loginQR
	if *byCode {
		mode = loginCode
	}
	return withTelegram(ctx, cfg, mode, func(ctx context.Context, api *tg.Client) error {
		users, err := api.UsersGetUsers(ctx, []tg.InputUserClass{&tg.InputUserSelf{}})
		if err != nil {
			return err
		}
		if len(users) > 0 {
			if u, ok := users[0].(*tg.User); ok {
				log.Printf("Вход выполнен: %s %s (@%s). Сессия: %s", u.FirstName, u.LastName, u.Username, cfg.SessionPath)
			}
		}
		return nil
	})
}
