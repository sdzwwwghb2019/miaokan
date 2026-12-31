package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// --- QR 编码器校验 -------------------------------------------------------
// 环境里没有 cv2 / pyzbar / qrcode 可解码验证，改用三层证据：
//  1. 已知向量：格式信息（M 掩码 0）、版本信息（V7–V10）、
//     数据码字（"A" 的位流按规格手算）。
//  2. BCH 性质：格式/版本信息去掩码后能被生成多项式整除。
//  3. 矩阵回读解码：从矩阵读格式信息拿掩码 → 去掩码 → 之字形
//     读码字 → 反交织 → 每块 RS 多项式在生成根处求值为零 →
//     解析 byte 模式载荷与填充，与原文逐字对上。
// 第 3 层走的是解码端路径，和编码端只共享分块表与规格本身。

func TestQRFormatAndVersionKnownVectors(t *testing.T) {
	// 纠错等级 M、掩码 0 的格式信息（规格表）：101010000010010
	if got := qrFormatBits(0); got != 0x5412 {
		t.Fatalf("format bits M/mask0 = %#x, want 0x5412", got)
	}
	for mask := 0; mask < 8; mask++ {
		bits := qrFormatBits(mask)
		unmasked := bits ^ 0x5412
		if unmasked>>10 != mask { // M 指示位 00，data = mask
			t.Fatalf("mask %d: data bits = %05b", mask, unmasked>>10)
		}
		if rem := qrBCHRemainder(unmasked, 0x537, 10); rem != 0 {
			t.Fatalf("mask %d: format BCH remainder = %d, want 0", mask, rem)
		}
	}
	// 版本信息已知表（规格 Annex）：V7–V10
	known := map[int]int{7: 0x07C94, 8: 0x085BC, 9: 0x09A99, 10: 0x0A4D3}
	for v, want := range known {
		if got := qrVersionBits(v); got != want {
			t.Fatalf("version bits V%d = %#x, want %#x", v, got, want)
		}
		if rem := qrBCHRemainder(qrVersionBits(v), 0x1F25, 12); rem != 0 {
			t.Fatalf("V%d version BCH remainder = %d", v, rem)
		}
	}
}

// qrBCHRemainder 多项式长除余数（测试侧独立实现）。
func qrBCHRemainder(value, generator, degree int) int {
	rem := value
	for i := 30; i >= degree; i-- {
		if rem&(1<<i) != 0 {
			rem ^= generator << (i - degree)
		}
	}
	return rem
}

func TestQRDataCodewordsVector(t *testing.T) {
	// "A" (0x41) 版本 1：0100 | 00000001 | 01000001 | 终止符 0000
	// = 40 14 10，其后 EC/11 交替填充到 16 个数据码字。
	want := []byte{0x40, 0x14, 0x10,
		0xEC, 0x11, 0xEC, 0x11, 0xEC, 0x11, 0xEC,
		0x11, 0xEC, 0x11, 0xEC, 0x11, 0xEC}
	got := qrEncodeData("A", 1)
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("codeword %d = %#02x, want %#02x (all: % x)", i, got[i], want[i], got)
		}
	}
}

func TestQRVersionSelection(t *testing.T) {
	cases := []struct{ n, want int }{
		{1, 1}, {14, 1}, {15, 2}, {26, 2}, {27, 3}, {42, 3}, {43, 4},
		{62, 4}, {63, 5}, {84, 5}, {85, 6}, {106, 6}, {107, 7},
		{122, 7}, {123, 8}, {152, 8}, {153, 9}, {180, 9}, {181, 10},
		{213, 10},
	}
	for _, c := range cases {
		v, err := qrChooseVersion(c.n)
		if err != nil || v != c.want {
			t.Fatalf("len %d: version %d err %v, want %d", c.n, v, err, c.want)
		}
	}
	if _, err := qrChooseVersion(214); err == nil {
		t.Fatal("214 bytes should not fit")
	}
	// 典型扫码 URL 落在版本 3–4，模块数别太密
	url := "http://192.168.1.100:54321/?t=AbCdEfGhIjKlMnOp"
	_, v, _, err := qrMatrix(url)
	if err != nil || v < 3 || v > 4 {
		t.Fatalf("typical URL version = %d err %v, want 3-4", v, err)
	}
}

// 测试侧 GF(256)，与编码端分开建表。
var testGFExp [512]byte

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		testGFExp[i] = byte(x)
		x <<= 1
		if x > 255 {
			x ^= 0x11D
		}
	}
	for i := 255; i < 512; i++ {
		testGFExp[i] = testGFExp[i-255]
	}
}

func testGFMul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	// 用对数表太像抄编码端，改 Russian peasant 乘法 + 约简
	res := 0
	aa, bb := int(a), int(b)
	for bb > 0 {
		if bb&1 == 1 {
			res ^= aa
		}
		aa <<= 1
		if aa&0x100 != 0 {
			aa ^= 0x11D
		}
		bb >>= 1
	}
	return byte(res)
}

// qrDecodeForTest 从矩阵回读载荷，任何一步对不上就报错。
func qrDecodeForTest(t *testing.T, m [][]bool, version int) string {
	t.Helper()
	size := len(m)
	if size != 17+4*version {
		t.Fatalf("size %d for version %d", size, version)
	}
	// 读格式信息第一份
	format := 0
	setBit := func(i int, dark bool) {
		if dark {
			format |= 1 << i
		}
	}
	for i := 0; i <= 5; i++ {
		setBit(i, m[i][8])
	}
	setBit(6, m[7][8])
	setBit(7, m[8][8])
	setBit(8, m[8][7])
	for i := 9; i < 15; i++ {
		setBit(i, m[8][14-i])
	}
	unmasked := format ^ 0x5412
	if rem := qrBCHRemainder(unmasked, 0x537, 10); rem != 0 {
		t.Fatalf("format BCH remainder %d", rem)
	}
	data5 := unmasked >> 10
	if data5>>3 != 0 {
		t.Fatalf("EC level indicator = %02b, want 00 (M)", data5>>3)
	}
	mask := data5 & 7
	// 第二份格式信息应一致
	format2 := 0
	for i := 0; i < 8; i++ {
		if m[8][size-1-i] {
			format2 |= 1 << i
		}
	}
	for i := 8; i < 15; i++ {
		if m[size-15+i][8] {
			format2 |= 1 << i
		}
	}
	if format2 != format {
		t.Fatalf("format copies differ: %015b vs %015b", format, format2)
	}
	if !m[size-8][8] {
		t.Fatal("dark module not dark")
	}
	// 功能模块地图（解码端按规格区域标）
	function := make([][]bool, size)
	for i := range function {
		function[i] = make([]bool, size)
	}
	mark := func(x, y int) {
		if x >= 0 && x < size && y >= 0 && y < size {
			function[y][x] = true
		}
	}
	for i := 0; i < size; i++ {
		mark(6, i)
		mark(i, 6)
	}
	for y := 0; y <= 8; y++ {
		for x := 0; x <= 8; x++ {
			mark(x, y)
		}
		for x := size - 8; x < size; x++ {
			mark(x, y)
		}
	}
	for y := size - 8; y < size; y++ {
		for x := 0; x <= 8; x++ {
			mark(x, y)
		}
	}
	centers := qrAlignCenters[version-1]
	for i, cy := range centers {
		for j, cx := range centers {
			if (i == 0 && j == 0) || (i == 0 && j == len(centers)-1) ||
				(i == len(centers)-1 && j == 0) {
				continue
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					mark(cx+dx, cy+dy)
				}
			}
		}
	}
	if version >= 7 {
		for y := 0; y < 6; y++ {
			for x := size - 11; x <= size-9; x++ {
				mark(x, y)
				mark(y, x)
			}
		}
		// 版本信息回读
		vbits := 0
		for i := 0; i < 18; i++ {
			if m[i/3][size-11+i%3] {
				vbits |= 1 << i
			}
		}
		if vbits != qrVersionBits(version) {
			t.Fatalf("version info = %#x, want %#x", vbits, qrVersionBits(version))
		}
	}
	// 之字形读位、去掩码
	var bits []bool
	for right := size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for vert := 0; vert < size; vert++ {
			for j := 0; j < 2; j++ {
				x := right - j
				y := vert
				if (right+1)&2 == 0 {
					y = size - 1 - vert
				}
				if function[y][x] {
					continue
				}
				dark := m[y][x]
				if qrMaskBit(mask, x, y) {
					dark = !dark
				}
				bits = append(bits, dark)
			}
		}
	}
	spec := qrMSpecs[version-1]
	totalCW := qrDataCodewords(version)
	for _, g := range spec.groups {
		totalCW += g.count * spec.ecPerBlock
	}
	if len(bits) != totalCW*8+qrRemainderBits[version-1] {
		t.Fatalf("data modules = %d bits, want %d codewords + %d remainder",
			len(bits), totalCW, qrRemainderBits[version-1])
	}
	codewords := make([]byte, totalCW)
	for i := 0; i < totalCW*8; i++ {
		if bits[i] {
			codewords[i/8] |= 1 << (7 - i%8)
		}
	}
	// 反交织
	var blockData [][]byte
	var blockEC [][]byte
	for _, g := range spec.groups {
		for i := 0; i < g.count; i++ {
			blockData = append(blockData, make([]byte, g.dataPerBlock))
			blockEC = append(blockEC, make([]byte, spec.ecPerBlock))
		}
	}
	pos := 0
	maxData := 0
	for _, b := range blockData {
		if len(b) > maxData {
			maxData = len(b)
		}
	}
	for i := 0; i < maxData; i++ {
		for _, b := range blockData {
			if i < len(b) {
				b[i] = codewords[pos]
				pos++
			}
		}
	}
	for i := 0; i < spec.ecPerBlock; i++ {
		for _, e := range blockEC {
			e[i] = codewords[pos]
			pos++
		}
	}
	// 每块：多项式在 alpha^0..alpha^(ec-1) 处求值应为零
	for bi := range blockData {
		full := append(append([]byte{}, blockData[bi]...), blockEC[bi]...)
		for root := 0; root < spec.ecPerBlock; root++ {
			x := testGFExp[root]
			acc := byte(0)
			for _, c := range full {
				acc = testGFMul(acc, x) ^ c
			}
			if acc != 0 {
				t.Fatalf("block %d syndrome at alpha^%d = %d, want 0", bi, root, acc)
			}
		}
	}
	// 拼回数据、解析 byte 模式
	var data []byte
	for _, b := range blockData {
		data = append(data, b...)
	}
	readBits := func(off, n int) int {
		v := 0
		for i := 0; i < n; i++ {
			p := off + i
			v = v<<1 | int((data[p/8]>>(7-p%8))&1)
		}
		return v
	}
	if mode := readBits(0, 4); mode != 0x4 {
		t.Fatalf("mode = %04b, want 0100", mode)
	}
	lb := qrLengthBits(version)
	length := readBits(4, lb)
	payload := make([]byte, length)
	for i := 0; i < length; i++ {
		payload[i] = byte(readBits(4+lb+i*8, 8))
	}
	return string(payload)
}

func TestQRMatrixRoundTripAllVersions(t *testing.T) {
	// 每个版本取一个刚好落进去的长度，含双组分块的 V8/V9/V10
	lengths := []int{14, 26, 42, 62, 84, 106, 122, 152, 180, 213}
	for i, n := range lengths {
		text := strings.Repeat("x", n-1) + "!"
		m, v, _, err := qrMatrix(text)
		if err != nil {
			t.Fatalf("len %d: %v", n, err)
		}
		if v != i+1 {
			t.Fatalf("len %d: version %d, want %d", n, v, i+1)
		}
		if got := qrDecodeForTest(t, m, v); got != text {
			t.Fatalf("V%d round trip mismatch (len %d)", v, len(got))
		}
	}
	// 真实形态：局域网 URL + 中文（UTF-8 字节流）
	for _, text := range []string{
		"http://192.168.1.100:54321/?t=AbCdEfGhIjKlMnOp",
		"http://10.0.0.8:12345/?t=0123456789abcdef",
		"喵看扫码输入测试",
	} {
		m, v, _, err := qrMatrix(text)
		if err != nil {
			t.Fatal(err)
		}
		if got := qrDecodeForTest(t, m, v); got != text {
			t.Fatalf("round trip %q -> %q", text, got)
		}
	}
}

func TestQRSVG(t *testing.T) {
	svg, err := qrSVG("http://192.168.1.100:54321/?t=AbCdEfGhIjKlMnOp")
	if err != nil {
		t.Fatal(err)
	}
	m, v, _, _ := qrMatrix("http://192.168.1.100:54321/?t=AbCdEfGhIjKlMnOp")
	total := len(m) + 8
	if !strings.Contains(svg, fmt.Sprintf(`viewBox="0 0 %d %d"`, total, total)) {
		t.Fatalf("svg viewBox wrong for V%d: %.120s", v, svg)
	}
	if !strings.Contains(svg, "<path") || !strings.Contains(svg, `fill="#ffffff"`) {
		t.Fatalf("svg missing bg/path: %.120s", svg)
	}
	if _, err := qrSVG(strings.Repeat("x", 300)); err == nil {
		t.Fatal("oversize should error")
	}
}

// --- 会话流程 ------------------------------------------------------------

func qrTestManager(ttl time.Duration) *qrInputManager {
	return newQRInputManager(qrInputOptions{
		ttl: ttl, listenAddr: "127.0.0.1:0", hostIP: "127.0.0.1",
	})
}

func qrGet(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestQRInputSessionFlow(t *testing.T) {
	m := qrTestManager(time.Minute)
	res, err := m.start([]byte("<html>phone page</html>"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.close()
	u, err := url.Parse(res.URL)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Port() == "" {
		t.Fatalf("bad url %q err %v", res.URL, err)
	}
	if tok := u.Query().Get("t"); len(tok) != 16 {
		t.Fatalf("token len = %d, want 16", len(tok))
	}
	if !strings.Contains(res.SVG, "<svg") {
		t.Fatal("start should return svg")
	}
	if p := m.poll(context.Background(), 0); p.State != "waiting" {
		t.Fatalf("poll = %s, want waiting", p.State)
	}
	// 手机打开页面
	code, body := qrGet(t, res.URL)
	if code != 200 || !strings.Contains(body, "phone page") {
		t.Fatalf("page code %d body %q", code, body)
	}
	// 错 token 打不开
	bad := strings.Replace(res.URL, u.Query().Get("t"), "wrongwrongwrong1", 1)
	if code, _ := qrGet(t, bad); code != http.StatusForbidden {
		t.Fatalf("bad token code = %d, want 403", code)
	}
	// 主服务路径不该出现在临时监听上
	if code, _ := qrGet(t, "http://"+u.Host+"/api/store?t="+u.Query().Get("t")); code != http.StatusNotFound {
		t.Fatalf("/api/store on temp listener code = %d, want 404", code)
	}
	submit := "http://" + u.Host + "/submit"
	// 空文本 / 超长不消费会话
	for _, text := range []string{"", "   ", strings.Repeat("片", qrInputMaxTextRunes+1)} {
		resp, err := http.PostForm(submit, url.Values{"t": {u.Query().Get("t")}, "text": {text}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("text %q code = %d, want 400", text, resp.StatusCode)
		}
	}
	if p := m.poll(context.Background(), 0); p.State != "waiting" {
		t.Fatalf("after bad submits poll = %s, want waiting", p.State)
	}
	// 正常提交（中文 + 首尾空格裁剪）
	resp, err := http.PostForm(submit, url.Values{
		"t": {u.Query().Get("t")}, "text": {"  庆余年  "},
	})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("submit code = %d", resp.StatusCode)
	}
	p := m.poll(context.Background(), 0)
	if p.State != "done" || p.Text != "庆余年" {
		t.Fatalf("poll = %+v, want done/庆余年", p)
	}
	// 一次性：再提交被拒（410 或监听已关连接失败，都算拒）
	resp2, err := http.PostForm(submit, url.Values{
		"t": {u.Query().Get("t")}, "text": {"再来一次"},
	})
	if err == nil {
		resp2.Body.Close()
		if resp2.StatusCode != http.StatusGone {
			t.Fatalf("second submit code = %d, want 410", resp2.StatusCode)
		}
	}
	// 结果不被 poll 消费，close 后清掉
	if p := m.poll(context.Background(), 0); p.State != "done" {
		t.Fatalf("second poll = %s, want done", p.State)
	}
	m.close()
	if p := m.poll(context.Background(), 0); p.State != "closed" || p.Text != "" {
		t.Fatalf("after close poll = %+v", p)
	}
}

func TestQRInputExpiryAndTokenFails(t *testing.T) {
	m := qrTestManager(80 * time.Millisecond)
	res, err := m.start(nil) // nil 页面走兜底页
	if err != nil {
		t.Fatal(err)
	}
	code, body := qrGet(t, res.URL)
	if code != 200 || !strings.Contains(body, "发到电视上搜") {
		t.Fatalf("fallback page code %d", code)
	}
	// 长轮询等到过期
	start := time.Now()
	p := m.poll(context.Background(), 5*time.Second)
	if p.State != "expired" {
		t.Fatalf("poll = %s, want expired", p.State)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("long poll did not wake on expiry")
	}
	// 监听已关
	if _, err := http.Get(res.URL); err == nil {
		t.Fatal("listener should be closed after expiry")
	}

	// token 猜错超限关会话
	m2 := qrTestManager(time.Minute)
	res2, err := m2.start(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m2.close()
	u, _ := url.Parse(res2.URL)
	bad := "http://" + u.Host + "/?t=wrongwrongwrong1"
	for i := 0; i < qrInputMaxTokenFails; i++ {
		resp, err := http.Get(bad)
		if err != nil {
			break // 关了也行
		}
		resp.Body.Close()
	}
	if p := m2.poll(context.Background(), 0); p.State != "expired" {
		t.Fatalf("after token fails poll = %s, want expired", p.State)
	}
}

func TestQRInputLongPollWakeAndReplace(t *testing.T) {
	m := qrTestManager(time.Minute)
	res, err := m.start(nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan qrPollResult, 1)
	go func() { done <- m.poll(context.Background(), 10*time.Second) }()
	time.Sleep(50 * time.Millisecond)
	u, _ := url.Parse(res.URL)
	resp, err := http.PostForm("http://"+u.Host+"/submit", url.Values{
		"t": {u.Query().Get("t")}, "text": {"流浪地球"},
	})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	select {
	case p := <-done:
		if p.State != "done" || p.Text != "流浪地球" {
			t.Fatalf("long poll = %+v", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("long poll did not wake on submit")
	}

	// 新 start 顶掉旧会话，旧链接失效
	old := res.URL
	res2, err := m.start(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.close()
	if res2.URL == old {
		t.Fatal("new session should have new token/port")
	}
	if p := m.poll(context.Background(), 0); p.State != "waiting" {
		t.Fatalf("poll = %s, want waiting", p.State)
	}
	// 旧监听已关（等一小下让 Close 落地）
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := http.Get(old); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("old listener still serving")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestQRInputHandlers(t *testing.T) {
	if len(lanIPv4Candidates()) == 0 {
		t.Skip("no LAN IPv4 in this environment")
	}
	s := &Server{assets: fstest.MapFS{
		"qr.html": {Data: []byte("<html>qr page</html>")},
	}}
	mux := http.NewServeMux()
	s.RegisterQRInputRoutes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()
	defer sharedQRInput.close()

	resp, err := http.Post(ts.URL+"/api/qr-input/start", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("start code %d: %s", resp.StatusCode, b)
	}
	var started qrStartResult
	if err := decodeJSONBody(resp, &started); err != nil {
		t.Fatal(err)
	}
	if started.URL == "" || !strings.Contains(started.SVG, "<svg") || started.TTLSeconds <= 0 {
		t.Fatalf("start result = %+v", started)
	}
	resp2, err := http.Get(ts.URL + "/api/qr-input/poll")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	var p qrPollResult
	if err := decodeJSONBody(resp2, &p); err != nil {
		t.Fatal(err)
	}
	if p.State != "waiting" {
		t.Fatalf("poll state = %s", p.State)
	}
	resp3, err := http.Post(ts.URL+"/api/qr-input/close", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
	if p := sharedQRInput.poll(context.Background(), 0); p.State != "closed" {
		t.Fatalf("after close state = %s", p.State)
	}
}

func decodeJSONBody(resp *http.Response, v any) error {
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func TestLANIPv4CandidatesSane(t *testing.T) {
	for _, s := range lanIPv4Candidates() {
		ip := net.ParseIP(s)
		if ip == nil || ip.To4() == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			t.Fatalf("bad candidate %q", s)
		}
	}
}
