package app

// 扫码输入（v1.1 队列第 10 项）：TV 搜索页显示二维码，手机扫码打开
// 局域网页面输入搜索词，提交后 TV 端自动填入并搜索。
//
// 约束（Scott 既定）：临时监听只在配对页打开期间存在、一次性
// token、超时自动关闭、无云中继。主服务仍只听 127.0.0.1（见
// main.go / mobile/mobile.go）；这里另起一个独立的临时 HTTP 监听，
// 只服务手机输入页与提交两个路由，会话结束（提交成功 / 超时 /
// TV 端关闭 / 换新会话）立刻关掉，不常驻、不暴露主服务的任何 API。
//
// 协调者接线：在 server.go 的 Handler() 里加一行
//
//	s.RegisterQRInputRoutes(mux)
//
// 即注册：
//
//	POST /api/qr-input/start  开始会话，返回 {url, svg, expiresAt, ttlSeconds, lanIPs}
//	GET  /api/qr-input/poll?wait=20  长轮询，返回 {state, text?, expiresAt}
//	POST /api/qr-input/close  关闭会话（关浮层 / 返回键时调用）
//
// state 取值：idle（还没开始）/ waiting（等手机提交）/ done（已收到，
// text 有值，监听已关）/ expired（超时或失败次数过多，监听已关）/
// closed（TV 端主动关闭）。done 结果保留到 close / 下一次 start，
// 长轮询不会把结果「消费」掉。
//
// 二维码不引入外部依赖（go.mod 只有 webview2，module cache 里也
// 没有 QR 库）：下面自带 byte 模式、纠错等级 M、版本 1–10 自适应
// 的 QR 编码器，输出 SVG。正确性由 qrinput_test.go 校验：格式信息
// 与版本信息对已知表、数据码字对规格手算向量、矩阵回读解码
// （去掩码 → 反交织 → RS 校验子为零 → 载荷还原）。

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	qrInputDefaultTTL    = 180 * time.Second // 配对页打开期间的有效期
	qrInputMaxTextRunes  = 100               // 搜索词上限，防灌爆
	qrInputMaxBodyBytes  = 4096
	qrInputMaxTokenFails = 10 // token 猜错次数上限，到了就关会话
	qrInputTokenBytes    = 12 // 96 bit，base64url 后 16 字符，URL 短、码不密
)

// --- 会话管理 ---------------------------------------------------------

type qrInputOptions struct {
	ttl        time.Duration
	listenAddr string // 默认 "0.0.0.0:0"（随机空闲端口）；测试用 127.0.0.1:0
	hostIP     string // 拼 URL 用的局域网 IP；空则自动探测；测试注入
	now        func() time.Time
}

type qrSession struct {
	token     string
	url       string
	expiresAt time.Time
	srv       *http.Server
	timer     *time.Timer
	fails     int
}

type qrInputManager struct {
	mu        sync.Mutex
	opts      qrInputOptions
	state     string // idle / waiting / done / expired / closed
	text      string
	expiresAt time.Time
	sess      *qrSession
	changed   chan struct{} // 状态变化广播：close 后重建
}

func newQRInputManager(opts qrInputOptions) *qrInputManager {
	if opts.ttl <= 0 {
		opts.ttl = qrInputDefaultTTL
	}
	if opts.listenAddr == "" {
		opts.listenAddr = "0.0.0.0:0"
	}
	if opts.now == nil {
		opts.now = time.Now
	}
	return &qrInputManager{opts: opts, state: "idle", changed: make(chan struct{})}
}

// 进程内单例：主服务只有一个，会话也只允许一个（新 start 顶掉旧的）。
var sharedQRInput = newQRInputManager(qrInputOptions{})

type qrStartResult struct {
	URL        string   `json:"url"`
	SVG        string   `json:"svg"`
	ExpiresAt  int64    `json:"expiresAt"` // unix 秒
	TTLSeconds int      `json:"ttlSeconds"`
	LANIPs     []string `json:"lanIPs"` // 候选局域网 IP，第一个是 URL 里用的
}

type qrPollResult struct {
	State     string `json:"state"`
	Text      string `json:"text,omitempty"`
	ExpiresAt int64  `json:"expiresAt,omitempty"`
}

// start 开一个新会话：生成一次性 token、起临时监听、拼局域网 URL、
// 生成二维码 SVG。pageHTML 是手机输入页（web/qr.html），由调用方
// 从嵌入资源里读；为空时用内置极简兜底页，功能不中断。
func (m *qrInputManager) start(pageHTML []byte) (qrStartResult, error) {
	hostIP := m.opts.hostIP
	candidates := []string{}
	if hostIP != "" {
		candidates = []string{hostIP}
	} else {
		candidates = lanIPv4Candidates()
		if len(candidates) == 0 {
			return qrStartResult{}, errors.New("没找到局域网地址，确认电视连着 Wi-Fi 或网线再试")
		}
		hostIP = candidates[0]
	}

	raw := make([]byte, qrInputTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return qrStartResult{}, fmt.Errorf("生成配对码失败: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)

	ln, err := net.Listen("tcp", m.opts.listenAddr)
	if err != nil {
		return qrStartResult{}, fmt.Errorf("临时监听失败: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	url := fmt.Sprintf("http://%s:%d/?t=%s", hostIP, port, token)
	svg, err := qrSVG(url)
	if err != nil {
		_ = ln.Close()
		return qrStartResult{}, err
	}
	if len(pageHTML) == 0 {
		pageHTML = []byte(qrFallbackPage)
	}

	m.mu.Lock()
	m.closeLocked("closed") // 顶掉旧会话（监听、定时器一起关）
	sess := &qrSession{
		token:     token,
		url:       url,
		expiresAt: m.opts.now().Add(m.opts.ttl),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		m.servePhonePage(sess, pageHTML, w, r)
	})
	mux.HandleFunc("/submit", func(w http.ResponseWriter, r *http.Request) {
		m.servePhoneSubmit(sess, w, r)
	})
	sess.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	sess.timer = time.AfterFunc(m.opts.ttl, func() { m.expire(sess) })
	m.sess = sess
	m.state = "waiting"
	m.text = ""
	m.expiresAt = sess.expiresAt
	m.broadcastLocked()
	m.mu.Unlock()

	go func() { _ = sess.srv.Serve(ln) }()

	return qrStartResult{
		URL:        url,
		SVG:        svg,
		ExpiresAt:  sess.expiresAt.Unix(),
		TTLSeconds: int(m.opts.ttl / time.Second),
		LANIPs:     candidates,
	}, nil
}

// poll 返回当前状态；wait > 0 且还在 waiting 时长轮询阻塞到状态
// 变化 / 超时 / ctx 取消。done 的结果不消费，重复 poll 一样拿到。
func (m *qrInputManager) poll(ctx context.Context, wait time.Duration) qrPollResult {
	deadline := m.opts.now().Add(wait)
	for {
		m.mu.Lock()
		res := qrPollResult{State: m.state, ExpiresAt: m.expiresAt.Unix()}
		if m.state == "done" {
			res.Text = m.text
		}
		changed := m.changed
		m.mu.Unlock()

		if res.State != "waiting" || wait <= 0 {
			return res
		}
		remain := time.Until(deadline)
		if remain <= 0 {
			return res
		}
		timer := time.NewTimer(remain)
		select {
		case <-changed:
			timer.Stop()
		case <-timer.C:
			return res
		case <-ctx.Done():
			timer.Stop()
			return res
		}
	}
}

// close 主动关会话（TV 关浮层 / 按返回）。done 结果一并清掉。
func (m *qrInputManager) close() {
	m.mu.Lock()
	m.closeLocked("closed")
	m.mu.Unlock()
}

func (m *qrInputManager) expire(sess *qrSession) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sess != sess || m.state != "waiting" {
		return
	}
	m.closeLocked("expired")
}

// closeLocked 关监听与定时器并落状态。调用方须持锁。
// state 传 "closed" / "expired"；done 状态下调用（顶掉旧会话）
// 不覆盖已送达的结果语义之外的东西——新 start 随后会重置。
func (m *qrInputManager) closeLocked(state string) {
	if m.sess != nil {
		if m.sess.timer != nil {
			m.sess.timer.Stop()
		}
		if m.sess.srv != nil {
			_ = m.sess.srv.Close()
		}
		m.sess = nil
	}
	if m.state == "waiting" || state == "closed" {
		m.state = state
	}
	if state == "closed" {
		m.text = ""
	}
	m.broadcastLocked()
}

func (m *qrInputManager) broadcastLocked() {
	close(m.changed)
	m.changed = make(chan struct{})
}

// --- 手机侧临时服务（只听配对期间，只认 token） ------------------------

func qrTokenOK(sess *qrSession, got string) bool {
	if len(got) != len(sess.token) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(sess.token)) == 1
}

// noteTokenFail 记一次 token 失败；超限关会话防爆破。返回是否还活着。
func (m *qrInputManager) noteTokenFail(sess *qrSession) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sess != sess {
		return
	}
	sess.fails++
	if sess.fails >= qrInputMaxTokenFails {
		m.closeLocked("expired")
	}
}

func qrPhoneHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy",
		"default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; form-action 'self'; base-uri 'none'")
}

func (m *qrInputManager) servePhonePage(sess *qrSession, pageHTML []byte, w http.ResponseWriter, r *http.Request) {
	qrPhoneHeaders(w)
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !qrTokenOK(sess, r.URL.Query().Get("t")) {
		m.noteTokenFail(sess)
		http.Error(w, "链接已失效，回电视上重新扫码", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(pageHTML)
}

func (m *qrInputManager) servePhoneSubmit(sess *qrSession, w http.ResponseWriter, r *http.Request) {
	qrPhoneHeaders(w)
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, qrInputMaxBodyBytes)
	token := r.URL.Query().Get("t")
	text := ""
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		var body struct {
			Token string `json:"token"`
			Text  string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "提交格式不对", http.StatusBadRequest)
			return
		}
		if body.Token != "" {
			token = body.Token
		}
		text = body.Text
	} else {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "提交格式不对", http.StatusBadRequest)
			return
		}
		if v := r.PostForm.Get("t"); v != "" {
			token = v
		}
		text = r.PostForm.Get("text")
	}
	if !qrTokenOK(sess, token) {
		m.noteTokenFail(sess)
		http.Error(w, "链接已失效，回电视上重新扫码", http.StatusForbidden)
		return
	}
	text = strings.TrimSpace(text)
	if text == "" {
		http.Error(w, "先输个片名嘛", http.StatusBadRequest)
		return
	}
	if utf8.RuneCountInString(text) > qrInputMaxTextRunes {
		http.Error(w, "太长啦，输短一点", http.StatusBadRequest)
		return
	}

	m.mu.Lock()
	if m.sess != sess || m.state != "waiting" {
		m.mu.Unlock()
		http.Error(w, "这次扫码已经用过了，回电视上重新扫码", http.StatusGone)
		return
	}
	m.state = "done"
	m.text = text
	if sess.timer != nil {
		sess.timer.Stop()
	}
	m.broadcastLocked()
	m.mu.Unlock()

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, qrDonePage)
	// 响应写完再关监听（立刻 Close 会掐断正在写的连接）。
	// 状态已是 done，关之前再来的提交会被上面的检查挡成 410。
	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = sess.srv.Close()
	}()
}

// --- 主服务侧 API（只在 127.0.0.1 上，TV 页面调用） --------------------

// RegisterQRInputRoutes 供协调者在 Handler() 里一行接线。
func (s *Server) RegisterQRInputRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/qr-input/start", s.handleQRInputStart)
	mux.HandleFunc("GET /api/qr-input/poll", s.handleQRInputPoll)
	mux.HandleFunc("POST /api/qr-input/close", s.handleQRInputClose)
}

func (s *Server) handleQRInputStart(w http.ResponseWriter, r *http.Request) {
	var page []byte
	if s.assets != nil {
		if b, err := fs.ReadFile(s.assets, "qr.html"); err == nil {
			page = b
		}
	}
	res, err := sharedQRInput.start(page)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleQRInputPoll(w http.ResponseWriter, r *http.Request) {
	wait := time.Duration(0)
	if v := r.URL.Query().Get("wait"); v != "" {
		if sec, err := strconv.Atoi(v); err == nil && sec > 0 {
			if sec > 25 {
				sec = 25
			}
			wait = time.Duration(sec) * time.Second
		}
	}
	writeJSON(w, http.StatusOK, sharedQRInput.poll(r.Context(), wait))
}

func (s *Server) handleQRInputClose(w http.ResponseWriter, r *http.Request) {
	sharedQRInput.close()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- 局域网 IP 探测 -----------------------------------------------------

// lanIPv4Candidates 返回按可达可能性排序的局域网 IPv4 候选。
// 电视多是 Wi-Fi / 有线单网卡，一般只有一个；多网卡（VPN、虚拟
// 网卡）时优先私有地址 + 物理网卡名，虚拟/隧道网卡降权。
// 路由器开了 AP 隔离时手机仍连不上，那是路由器设置，代码无解，
// UI 把 URL 明文显示出来方便排查。
func lanIPv4Candidates() []string {
	type cand struct {
		ip    string
		score int
	}
	var cands []cand
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		name := strings.ToLower(iface.Name)
		ifaceScore := 0
		switch {
		case strings.Contains(name, "wlan") || strings.Contains(name, "wifi") ||
			strings.Contains(name, "eth") || strings.HasPrefix(name, "en"):
			ifaceScore += 20
		}
		for _, bad := range []string{"tun", "vpn", "docker", "veth", "vmware",
			"virtual", "tailscale", "zerotier", "bridge", "vbox", "hyper-v"} {
			if strings.Contains(name, bad) {
				ifaceScore -= 50
			}
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			ip4 := ip.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() ||
				ip4.IsMulticast() || ip4.IsUnspecified() {
				continue
			}
			score := ifaceScore
			if ip4.IsPrivate() {
				score += 100
				switch {
				case ip4[0] == 192 && ip4[1] == 168:
					score += 10
				case ip4[0] == 10:
					score += 5
				case ip4[0] == 172:
					score += 5
				}
			}
			cands = append(cands, cand{ip4.String(), score})
		}
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].score > cands[j].score })
	seen := map[string]bool{}
	out := []string{}
	for _, c := range cands {
		if !seen[c.ip] {
			seen[c.ip] = true
			out = append(out, c.ip)
		}
	}
	return out
}

// 手机页兜底（qr.html 没进嵌入资源时用，功能等价、样式极简）。
const qrFallbackPage = `<!DOCTYPE html><html lang="zh-CN"><head><meta charset="UTF-8">` +
	`<meta name="viewport" content="width=device-width, initial-scale=1"><title>喵看扫码输入</title></head>` +
	`<body style="font-family:sans-serif;padding:24px"><h2>想看点啥？</h2>` +
	`<form method="post" action="/submit"><input type="hidden" name="t" id="t">` +
	`<input name="text" maxlength="100" autofocus placeholder="输个片名" ` +
	`style="font-size:20px;width:100%;padding:12px;box-sizing:border-box">` +
	`<button type="submit" style="font-size:20px;width:100%;padding:12px;margin-top:12px">发到电视上搜</button></form>` +
	`<script>document.getElementById('t').value=new URLSearchParams(location.search).get('t')||'';</script>` +
	`</body></html>`

const qrDonePage = `<!DOCTYPE html><html lang="zh-CN"><head><meta charset="UTF-8">` +
	`<meta name="viewport" content="width=device-width, initial-scale=1"><title>已发送</title></head>` +
	`<body style="font-family:sans-serif;padding:24px;text-align:center">` +
	`<h2>发好啦，去电视上看吧</h2><p>这个页面可以关掉了。</p></body></html>`

// --- QR 编码器（byte 模式 / 纠错 M / 版本 1–10） ------------------------
//
// 按 ISO/IEC 18004 实现：位流（模式 0100 + 长度 + 数据 + 终止符 +
// 填充）→ 分块 Reed-Solomon 纠错 → 交织 → 功能图案 → 数据放置 →
// 8 种掩码逐一试、罚分最低者胜 → 格式/版本信息。URL 最长约
// 60 字符，实际落在版本 3–5；上限做到版本 10（213 字节）留余量。

type qrBlockGroup struct{ count, dataPerBlock int }

type qrVersionSpec struct {
	ecPerBlock int
	groups     []qrBlockGroup
}

// 纠错等级 M 的分块表（版本 1–10）。数据码字总数 + ecPerBlock×块数
// = 该版本总码字数，byte 容量 = 数据码字 - 2（版本 10 长度域
// 16 bit，为 -3）：14/26/42/62/84/106/122/152/180/213。
var qrMSpecs = []qrVersionSpec{
	{10, []qrBlockGroup{{1, 16}}},          // V1
	{16, []qrBlockGroup{{1, 28}}},          // V2
	{26, []qrBlockGroup{{1, 44}}},          // V3
	{18, []qrBlockGroup{{2, 32}}},          // V4
	{24, []qrBlockGroup{{2, 43}}},          // V5
	{16, []qrBlockGroup{{4, 27}}},          // V6
	{18, []qrBlockGroup{{4, 31}}},          // V7
	{22, []qrBlockGroup{{2, 38}, {2, 39}}}, // V8
	{22, []qrBlockGroup{{3, 36}, {2, 37}}}, // V9
	{26, []qrBlockGroup{{4, 43}, {1, 44}}}, // V10
}

var qrAlignCenters = [][]int{
	nil,
	{6, 18},
	{6, 22},
	{6, 26},
	{6, 30},
	{6, 34},
	{6, 22, 38},
	{6, 24, 42},
	{6, 26, 46},
	{6, 28, 50},
}

var qrRemainderBits = []int{0, 7, 7, 7, 7, 7, 0, 0, 0, 0}

func qrDataCodewords(version int) int {
	n := 0
	for _, g := range qrMSpecs[version-1].groups {
		n += g.count * g.dataPerBlock
	}
	return n
}

func qrLengthBits(version int) int {
	if version >= 10 {
		return 16
	}
	return 8
}

func qrChooseVersion(nbytes int) (int, error) {
	for v := 1; v <= len(qrMSpecs); v++ {
		if 4+qrLengthBits(v)+nbytes*8 <= qrDataCodewords(v)*8 {
			return v, nil
		}
	}
	return 0, fmt.Errorf("内容太长，二维码装不下（%d 字节）", nbytes)
}

// qrEncodeData 拼数据码字（未分块、未加纠错），测试拿它对向量。
func qrEncodeData(text string, version int) []byte {
	var bits []bool
	appendBits := func(val, n int) {
		for i := n - 1; i >= 0; i-- {
			bits = append(bits, (val>>i)&1 == 1)
		}
	}
	appendBits(0x4, 4) // byte 模式 0100
	appendBits(len(text), qrLengthBits(version))
	for i := 0; i < len(text); i++ {
		appendBits(int(text[i]), 8)
	}
	capacity := qrDataCodewords(version) * 8
	term := capacity - len(bits)
	if term > 4 {
		term = 4
	}
	appendBits(0, term)
	for len(bits)%8 != 0 {
		bits = append(bits, false)
	}
	pads := []int{0xEC, 0x11}
	for i := 0; len(bits) < capacity; i++ {
		appendBits(pads[i%2], 8)
	}
	out := make([]byte, capacity/8)
	for i, b := range bits {
		if b {
			out[i/8] |= 1 << (7 - i%8)
		}
	}
	return out
}

// GF(256)，本原多项式 x^8+x^4+x^3+x^2+1 (0x11D)。
var qrGFExp [512]byte
var qrGFLog [256]byte

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		qrGFExp[i] = byte(x)
		qrGFLog[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11D
		}
	}
	for i := 255; i < 512; i++ {
		qrGFExp[i] = qrGFExp[i-255]
	}
}

func qrGFMul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	return qrGFExp[int(qrGFLog[a])+int(qrGFLog[b])]
}

// qrRSDivisor 生成 degree 次的 RS 生成多项式系数（不含最高次项）。
func qrRSDivisor(degree int) []byte {
	result := make([]byte, degree)
	result[degree-1] = 1
	root := byte(1)
	for i := 0; i < degree; i++ {
		for j := range result {
			result[j] = qrGFMul(result[j], root)
			if j+1 < len(result) {
				result[j] ^= result[j+1]
			}
		}
		root = qrGFMul(root, 0x02)
	}
	return result
}

func qrRSRemainder(data, divisor []byte) []byte {
	result := make([]byte, len(divisor))
	for _, b := range data {
		factor := b ^ result[0]
		copy(result, result[1:])
		result[len(result)-1] = 0
		for i := range result {
			result[i] ^= qrGFMul(divisor[i], factor)
		}
	}
	return result
}

// qrInterleaved 分块、算纠错、交织，返回最终码字序列。
func qrInterleaved(text string, version int) []byte {
	spec := qrMSpecs[version-1]
	data := qrEncodeData(text, version)
	var blocks [][]byte
	var ecs [][]byte
	divisor := qrRSDivisor(spec.ecPerBlock)
	off := 0
	for _, g := range spec.groups {
		for i := 0; i < g.count; i++ {
			blk := data[off : off+g.dataPerBlock]
			off += g.dataPerBlock
			blocks = append(blocks, blk)
			ecs = append(ecs, qrRSRemainder(blk, divisor))
		}
	}
	var out []byte
	maxData := 0
	for _, b := range blocks {
		if len(b) > maxData {
			maxData = len(b)
		}
	}
	for i := 0; i < maxData; i++ {
		for _, b := range blocks {
			if i < len(b) {
				out = append(out, b[i])
			}
		}
	}
	for i := 0; i < spec.ecPerBlock; i++ {
		for _, e := range ecs {
			out = append(out, e[i])
		}
	}
	return out
}

// qrFormatBits 格式信息 15 bit：纠错等级 M 指示位 00 + 掩码 3 bit，
// BCH(15,5) 生成多项式 0x537，最后异或掩码 0x5412。
func qrFormatBits(mask int) int {
	data := mask // M = 0b00，data = 00<<3 | mask
	rem := data
	for i := 0; i < 10; i++ {
		rem = (rem << 1) ^ ((rem >> 9) * 0x537)
	}
	return (data<<10 | rem) ^ 0x5412
}

// qrVersionBits 版本信息 18 bit（版本 >= 7 才有），BCH 生成 0x1F25。
func qrVersionBits(version int) int {
	rem := version
	for i := 0; i < 12; i++ {
		rem = (rem << 1) ^ ((rem >> 11) * 0x1F25)
	}
	return version<<12 | rem
}

func qrMaskBit(mask, x, y int) bool {
	switch mask {
	case 0:
		return (x+y)%2 == 0
	case 1:
		return y%2 == 0
	case 2:
		return x%3 == 0
	case 3:
		return (x+y)%3 == 0
	case 4:
		return (y/2+x/3)%2 == 0
	case 5:
		return (x*y)%2+(x*y)%3 == 0
	case 6:
		return ((x*y)%2+(x*y)%3)%2 == 0
	default:
		return ((x+y)%2+(x*y)%3)%2 == 0
	}
}

// qrMatrix 编码为模块矩阵（true=深色），返回矩阵、版本、掩码。
func qrMatrix(text string) ([][]bool, int, int, error) {
	version, err := qrChooseVersion(len(text))
	if err != nil {
		return nil, 0, 0, err
	}
	size := 17 + 4*version
	modules := make([][]int8, size) // -1 未定，0 浅，1 深
	function := make([][]bool, size)
	for i := range modules {
		modules[i] = make([]int8, size)
		function[i] = make([]bool, size)
		for j := range modules[i] {
			modules[i][j] = -1
		}
	}
	setFn := func(x, y int, dark bool) {
		if x < 0 || x >= size || y < 0 || y >= size {
			return
		}
		if dark {
			modules[y][x] = 1
		} else {
			modules[y][x] = 0
		}
		function[y][x] = true
	}
	// 时序图案
	for i := 0; i < size; i++ {
		setFn(6, i, i%2 == 0)
		setFn(i, 6, i%2 == 0)
	}
	// 定位图案（三个角）
	for _, c := range [][2]int{{3, 3}, {size - 4, 3}, {3, size - 4}} {
		for dy := -4; dy <= 4; dy++ {
			for dx := -4; dx <= 4; dx++ {
				dist := dx
				if dy > dist || -dy > dist {
					if dy >= 0 {
						dist = dy
					} else {
						dist = -dy
					}
				}
				if dx < 0 && -dx > dist {
					dist = -dx
				}
				setFn(c[0]+dx, c[1]+dy, dist != 2 && dist != 4)
			}
		}
	}
	// 校正图案
	centers := qrAlignCenters[version-1]
	for i, cy := range centers {
		for j, cx := range centers {
			if (i == 0 && j == 0) || (i == 0 && j == len(centers)-1) ||
				(i == len(centers)-1 && j == 0) {
				continue
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					adx, ady := dx, dy
					if adx < 0 {
						adx = -adx
					}
					if ady < 0 {
						ady = -ady
					}
					dist := adx
					if ady > dist {
						dist = ady
					}
					setFn(cx+dx, cy+dy, dist != 1)
				}
			}
		}
	}
	// 版本信息
	if version >= 7 {
		bits := qrVersionBits(version)
		for i := 0; i < 18; i++ {
			dark := (bits>>i)&1 == 1
			setFn(size-11+i%3, i/3, dark)
			setFn(i/3, size-11+i%3, dark)
		}
	}
	drawFormat := func(mask int) {
		bits := qrFormatBits(mask)
		bit := func(i int) bool { return (bits>>i)&1 == 1 }
		for i := 0; i <= 5; i++ {
			setFn(8, i, bit(i))
		}
		setFn(8, 7, bit(6))
		setFn(8, 8, bit(7))
		setFn(7, 8, bit(8))
		for i := 9; i < 15; i++ {
			setFn(14-i, 8, bit(i))
		}
		for i := 0; i < 8; i++ {
			setFn(size-1-i, 8, bit(i))
		}
		for i := 8; i < 15; i++ {
			setFn(8, size-15+i, bit(i))
		}
		setFn(8, size-8, true) // 深色模块
	}
	drawFormat(0) // 先占位标出功能模块，选完掩码再画真的

	// 数据放置（之字形，从右下往上）
	codewords := qrInterleaved(text, version)
	totalBits := len(codewords)*8 + qrRemainderBits[version-1]
	bitAt := func(i int) bool {
		if i >= len(codewords)*8 {
			return false // 余数位填 0
		}
		return (codewords[i/8]>>(7-i%8))&1 == 1
	}
	idx := 0
	for right := size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for vert := 0; vert < size; vert++ {
			for j := 0; j < 2; j++ {
				x := right - j
				upward := (right+1)&2 == 0
				y := vert
				if upward {
					y = size - 1 - vert
				}
				if !function[y][x] && idx < totalBits {
					if bitAt(idx) {
						modules[y][x] = 1
					} else {
						modules[y][x] = 0
					}
					idx++
				}
			}
		}
	}

	// 试 8 种掩码，罚分最低者胜（平局取小号，确定性输出）
	bestMask, bestPenalty := 0, -1
	var best [][]bool
	for mask := 0; mask < 8; mask++ {
		drawFormat(mask)
		candidate := make([][]bool, size)
		for y := 0; y < size; y++ {
			candidate[y] = make([]bool, size)
			for x := 0; x < size; x++ {
				dark := modules[y][x] == 1
				if !function[y][x] && qrMaskBit(mask, x, y) {
					dark = !dark
				}
				candidate[y][x] = dark
			}
		}
		p := qrPenalty(candidate)
		if bestPenalty < 0 || p < bestPenalty {
			bestMask, bestPenalty, best = mask, p, candidate
		}
	}
	return best, version, bestMask, nil
}

// qrPenalty 掩码罚分四规则（ISO 18004）：同色长串、2×2 色块、
// 类定位图案、深浅比例。只影响选哪个掩码，不影响可解码性——
// 格式信息里写了掩码号，扫码端照着去掩码。
func qrPenalty(m [][]bool) int {
	size := len(m)
	score := 0
	// 规则一：行/列同色串 >= 5
	line := make([]bool, size)
	for pass := 0; pass < 2; pass++ {
		for i := 0; i < size; i++ {
			for j := 0; j < size; j++ {
				if pass == 0 {
					line[j] = m[i][j]
				} else {
					line[j] = m[j][i]
				}
			}
			run, runColor := 1, line[0]
			for j := 1; j < size; j++ {
				if line[j] == runColor {
					run++
				} else {
					if run >= 5 {
						score += 3 + run - 5
					}
					run, runColor = 1, line[j]
				}
			}
			if run >= 5 {
				score += 3 + run - 5
			}
			// 规则三：1011101 前后带 4 个浅色
			for j := 0; j+11 <= size; j++ {
				pat := line[j : j+11]
				if qrIsFinderLike(pat) {
					score += 40
				}
			}
		}
	}
	// 规则二：2×2 同色块
	for y := 0; y+1 < size; y++ {
		for x := 0; x+1 < size; x++ {
			if m[y][x] == m[y][x+1] && m[y][x] == m[y+1][x] && m[y][x] == m[y+1][x+1] {
				score += 3
			}
		}
	}
	// 规则四：深色比例偏离 50%
	dark := 0
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			if m[y][x] {
				dark++
			}
		}
	}
	total := size * size
	k := (absInt(dark*20-total*10) + total - 1) / total
	if k > 0 {
		score += (k - 1) * 10
	}
	return score
}

func qrIsFinderLike(p []bool) bool {
	// 00001011101 或 10111010000
	a := []bool{false, false, false, false, true, false, true, true, true, false, true}
	b := []bool{true, false, true, true, true, false, true, false, false, false, false}
	matchA, matchB := true, true
	for i := range p {
		if p[i] != a[i] {
			matchA = false
		}
		if p[i] != b[i] {
			matchB = false
		}
	}
	return matchA || matchB
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// qrSVG 生成带 4 模块静区的 SVG（白底黑码），行内同色段合并成
// 一条 path，体积小、TV WebView 83 直接 innerHTML 即可。
func qrSVG(text string) (string, error) {
	matrix, _, _, err := qrMatrix(text)
	if err != nil {
		return "", err
	}
	size := len(matrix)
	total := size + 8
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" role="img" aria-label="扫码输入二维码" shape-rendering="crispEdges">`, total, total)
	fmt.Fprintf(&b, `<rect width="%d" height="%d" fill="#ffffff"/>`, total, total)
	b.WriteString(`<path fill="#000000" d="`)
	for y := 0; y < size; y++ {
		x := 0
		for x < size {
			if !matrix[y][x] {
				x++
				continue
			}
			start := x
			for x < size && matrix[y][x] {
				x++
			}
			fmt.Fprintf(&b, "M%d %dh%dv1h-%dz", start+4, y+4, x-start, x-start)
		}
	}
	b.WriteString(`"/></svg>`)
	return b.String(), nil
}
