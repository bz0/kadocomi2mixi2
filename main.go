// kadocomi2mixi2: カドコミのフォロー作品の更新を検知して mixi2 に投稿する。
//
// 必要な環境変数:
//
//	KADOCOMI_EMAIL, KADOCOMI_PASSWORD           カドコミのログイン情報
//	MIXI2_CLIENT_ID, MIXI2_CLIENT_SECRET,
//	MIXI2_TOKEN_URL, MIXI2_API_ADDRESS          mixi2 アプリの認証情報
//	MIXI2_AUTH_KEY      (任意) x-auth-key ヘッダ
//	STATE_FILE          (任意) 既定 state.json
//	DRY_RUN=1           (任意) 投稿せずに投稿内容を表示する（state も更新しない）
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mixigroup/mixi2-application-sdk-go/auth"
	apiv1 "github.com/mixigroup/mixi2-application-sdk-go/gen/go/social/mixi/application/service/application_api/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

const (
	userAgent   = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	siteBase    = "https://comic-walker.com"
	idBase      = "https://id.comic-walker.com"
	maxPostRune = 149 // mixi2 の本文上限
)

// ---------- state ----------

type WorkState struct {
	Title             string `json:"title"`
	LatestEpisodeID   string `json:"latestEpisodeId"`
	LatestEpisodeCode string `json:"latestEpisodeCode"`
	LatestEpisodeName string `json:"latestEpisodeName"`
}

type State struct {
	Works map[string]WorkState `json:"works"` // key: 作品コード (KC_xxxxxx_S)
}

func loadState(path string) (*State, bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &State{Works: map[string]WorkState{}}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var s State
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, false, fmt.Errorf("parse %s: %w", path, err)
	}
	if s.Works == nil {
		s.Works = map[string]WorkState{}
	}
	return &s, true, nil
}

func saveState(path string, s *State) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// ---------- KADOCOMI ----------

type kadocomi struct{ hc *http.Client }

func newKadocomi() *kadocomi {
	jar, _ := cookiejar.New(nil)
	return &kadocomi{hc: &http.Client{Jar: jar, Timeout: 30 * time.Second}}
}

func (k *kadocomi) do(method, u string, body io.Reader, contentType string) (*http.Response, []byte, error) {
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept-Language", "ja")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := k.hc.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, b, err
}

func (k *kadocomi) getJSON(u string, v any) error {
	resp, b, err := k.do("GET", u, nil, "")
	if err != nil {
		return err
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("GET %s: HTTP %d", u, resp.StatusCode)
	}
	return json.Unmarshal(b, v)
}

// login は NextAuth (cw-idp) → id.comic-walker.com の OAuth フローでログインする。
func (k *kadocomi) login(email, password string) error {
	var csrf struct {
		CsrfToken string `json:"csrfToken"`
	}
	if err := k.getJSON(siteBase+"/api/auth/csrf", &csrf); err != nil {
		return fmt.Errorf("csrf: %w", err)
	}

	form := url.Values{"csrfToken": {csrf.CsrfToken}, "callbackUrl": {siteBase + "/"}, "json": {"true"}}
	resp, b, err := k.do("POST", siteBase+"/api/auth/signin/cw-idp", strings.NewReader(form.Encode()), "application/x-www-form-urlencoded")
	if err != nil {
		return fmt.Errorf("signin: %w", err)
	}
	var signin struct {
		URL string `json:"url"`
	}
	if resp.StatusCode != 200 || json.Unmarshal(b, &signin) != nil || signin.URL == "" {
		return fmt.Errorf("signin: unexpected response HTTP %d", resp.StatusCode)
	}
	authorizeURL := signin.URL

	// ログイン画面まで進めて id 側の Cookie を受け取る
	if _, _, err := k.do("GET", authorizeURL, nil, ""); err != nil {
		return fmt.Errorf("authorize: %w", err)
	}

	cred, _ := json.Marshal(map[string]string{"email": email, "password": password})
	resp, b, err = k.do("POST", idBase+"/api/v1/login", bytes.NewReader(cred), "application/json")
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	switch resp.StatusCode {
	case 200, 201, 204:
	case 404:
		return errors.New("login: メールアドレスまたはパスワードが違います")
	case 403:
		return errors.New("login: アカウントが停止されています（またはアクセスがブロックされました）")
	default:
		return fmt.Errorf("login: HTTP %d: %.200s", resp.StatusCode, b)
	}

	// ログイン済みの状態で authorize を再度踏むと、コールバック経由でセッション Cookie が付く
	if _, _, err := k.do("GET", authorizeURL, nil, ""); err != nil {
		return fmt.Errorf("authorize after login: %w", err)
	}

	var sess map[string]any
	if err := k.getJSON(siteBase+"/api/auth/session", &sess); err != nil {
		return fmt.Errorf("session: %w", err)
	}
	if _, ok := sess["user"]; !ok {
		return errors.New("login: セッションを確立できませんでした（追加認証が必要な可能性があります）")
	}
	return nil
}

var workCodeRe = regexp.MustCompile(`^KC_[0-9A-Za-z]+_S$`)

// findWorkCodes は JSON の中から作品コードらしき "code" を集める（レスポンス形式の変化に強くするため）。
func findWorkCodes(v any, out map[string]bool) {
	switch t := v.(type) {
	case map[string]any:
		for key, val := range t {
			if s, ok := val.(string); ok && (key == "code" || key == "workCode") && workCodeRe.MatchString(s) {
				out[s] = true
			}
			findWorkCodes(val, out)
		}
	case []any:
		for _, val := range t {
			findWorkCodes(val, out)
		}
	}
}

// followedWorks はフォロー中の作品コード一覧を返す。
func (k *kadocomi) followedWorks() ([]string, error) {
	const limit = 100
	codes := map[string]bool{}
	for offset := 0; ; offset += limit {
		u := fmt.Sprintf("%s/api/follows/series?limit=%d&offset=%d&sortBy=publish", siteBase, limit, offset)
		var page struct {
			Pagination struct {
				Total int `json:"total"`
			} `json:"pagination"`
			Contents []any `json:"contents"`
		}
		resp, b, err := k.do("GET", u, nil, "")
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("follow list: HTTP %d", resp.StatusCode)
		}
		if err := json.Unmarshal(b, &page); err != nil {
			return nil, fmt.Errorf("follow list: %w", err)
		}
		before := len(codes)
		findWorkCodes(page.Contents, codes)
		if len(page.Contents) > 0 && len(codes) == before {
			return nil, fmt.Errorf("follow list: 作品コードを見つけられません（レスポンス形式が変わった可能性）: %.300s", b)
		}
		if len(page.Contents) < limit || offset+limit >= page.Pagination.Total {
			break
		}
	}
	out := make([]string, 0, len(codes))
	for c := range codes {
		out = append(out, c)
	}
	sort.Strings(out)
	return out, nil
}

type episode struct {
	ID         string    `json:"id"`
	Code       string    `json:"code"`
	Title      string    `json:"title"`
	SubTitle   string    `json:"subTitle"`
	UpdateDate time.Time `json:"updateDate"`
}

type workDetail struct {
	Work struct {
		Code  string `json:"code"`
		Title string `json:"title"`
	} `json:"work"`
	LatestEpisodes struct {
		Result []episode `json:"result"`
	} `json:"latestEpisodes"`
}

func (k *kadocomi) work(code string) (*workDetail, error) {
	var d workDetail
	if err := k.getJSON(siteBase+"/api/contents/details/work?workCode="+url.QueryEscape(code), &d); err != nil {
		return nil, err
	}
	return &d, nil
}

// ---------- mixi2 ----------

type poster interface {
	Post(ctx context.Context, text string) error
}

type dryRunPoster struct{}

func (dryRunPoster) Post(_ context.Context, text string) error {
	fmt.Printf("----- [DRY_RUN] 投稿内容 -----\n%s\n", text)
	return nil
}

type mixi2Poster struct {
	auth   auth.Authenticator
	client apiv1.ApplicationServiceClient
}

func newMixi2Poster() (*mixi2Poster, func(), error) {
	var opts []auth.AuthenticatorOption
	if k := os.Getenv("MIXI2_AUTH_KEY"); k != "" {
		opts = append(opts, auth.WithAuthKey(k))
	}
	a, err := auth.NewAuthenticator(mustEnv("MIXI2_CLIENT_ID"), mustEnv("MIXI2_CLIENT_SECRET"), mustEnv("MIXI2_TOKEN_URL"), opts...)
	if err != nil {
		return nil, nil, fmt.Errorf("mixi2 auth: %w", err)
	}
	conn, err := grpc.NewClient(mustEnv("MIXI2_API_ADDRESS"), grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{})))
	if err != nil {
		return nil, nil, fmt.Errorf("mixi2 connect: %w", err)
	}
	return &mixi2Poster{auth: a, client: apiv1.NewApplicationServiceClient(conn)}, func() { conn.Close() }, nil
}

func (p *mixi2Poster) Post(ctx context.Context, text string) error {
	ctx, err := p.auth.AuthorizedContext(ctx)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err = p.client.CreatePost(ctx, &apiv1.CreatePostRequest{Text: text})
	return err
}

// buildPost は 149 文字に収まるよう作品名を切り詰めて本文を作る。
func buildPost(title, epTitle, link string) string {
	tmpl := func(t string) string {
		return fmt.Sprintf("【更新】%s\n%s\n%s", t, epTitle, link)
	}
	s := tmpl(title)
	if over := utf8.RuneCountInString(s) - maxPostRune; over > 0 {
		r := []rune(title)
		keep := len(r) - over - 1
		if keep < 1 {
			keep = 1
		}
		s = tmpl(string(r[:keep]) + "…")
	}
	return s
}

// ---------- main ----------

func mustEnv(k string) string {
	v := os.Getenv(k)
	if v == "" {
		log.Fatalf("環境変数 %s が設定されていません", k)
	}
	return v
}

func main() {
	log.SetFlags(0)
	statePath := os.Getenv("STATE_FILE")
	if statePath == "" {
		statePath = "state.json"
	}
	dryRun := os.Getenv("DRY_RUN") != ""

	state, existed, err := loadState(statePath)
	if err != nil {
		log.Fatal(err)
	}

	k := newKadocomi()
	if err := k.login(mustEnv("KADOCOMI_EMAIL"), mustEnv("KADOCOMI_PASSWORD")); err != nil {
		log.Fatal(err)
	}
	codes, err := k.followedWorks()
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("フォロー中: %d 作品", len(codes))

	var p poster = dryRunPoster{}
	if !dryRun {
		mp, closeFn, err := newMixi2Poster()
		if err != nil {
			log.Fatal(err)
		}
		defer closeFn()
		p = mp
	}

	ctx := context.Background()
	now := time.Now()
	failed := 0
	for i, code := range codes {
		if i > 0 {
			time.Sleep(time.Second) // サイトに負荷をかけない
		}
		d, err := k.work(code)
		if err != nil {
			log.Printf("WARN %s: %v", code, err)
			failed++
			continue
		}
		// 公開済みの中で最新の話
		var latest *episode
		for j := range d.LatestEpisodes.Result {
			e := &d.LatestEpisodes.Result[j]
			if e.UpdateDate.IsZero() || !e.UpdateDate.After(now) {
				latest = e
				break
			}
		}
		if latest == nil {
			continue
		}
		next := WorkState{Title: d.Work.Title, LatestEpisodeID: latest.ID, LatestEpisodeCode: latest.Code, LatestEpisodeName: latest.Title}
		prev, known := state.Works[code]

		switch {
		case !existed || !known:
			// 初回実行・新しくフォローした作品は記録だけ（過去分を一斉投稿しない）
			log.Printf("記録: %s / %s", d.Work.Title, latest.Title)
		case prev.LatestEpisodeID == latest.ID:
			continue
		default:
			link := fmt.Sprintf("%s/detail/%s/episodes/%s", siteBase, code, latest.Code)
			epTitle := latest.Title
			if latest.SubTitle != "" {
				epTitle += " " + latest.SubTitle
			}
			text := buildPost(d.Work.Title, epTitle, link)
			if err := p.Post(ctx, text); err != nil {
				log.Printf("ERROR 投稿失敗 %s: %v", code, err)
				failed++
				continue // state を更新しないので次回再試行される
			}
			log.Printf("投稿: %s / %s", d.Work.Title, epTitle)
		}
		state.Works[code] = next
	}

	if dryRun {
		log.Print("DRY_RUN のため state は保存しません")
	} else if err := saveState(statePath, state); err != nil {
		log.Fatal(err)
	}
	if failed > 0 {
		log.Fatalf("%d 件でエラーがありました", failed)
	}
}
