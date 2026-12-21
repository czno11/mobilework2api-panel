// mwlogin 命令行登录工具：SIM 授权推送 / 短信验证码 / 账密登录，
// 成功后写入 auths/mw-<id>.json（0600）。不打印 token。
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mobilework2api-panel/internal/mwauth"
)

func main() {
	var (
		simMode      = flag.Bool("sim", false, "手机 SIM 授权推送登录（默认方式）")
		smsMode      = flag.Bool("sms", false, "短信验证码登录")
		passwordMode = flag.Bool("password", false, "账号密码登录（密码从环境变量 MW_PWD 读取）")
		balanceMode  = flag.Bool("balance", false, "查询 auth_dir 中各账号的剩余/总额度并打印")
		phone        = flag.String("phone", "", "手机号（SIM / 短信登录）")
		user         = flag.String("user", "", "用户名（账密登录）")
		code         = flag.String("code", "", "短信验证码（留空则交互输入）")
		oauthBase    = flag.String("oauth-base", "", "认证网关地址（默认 "+mwauth.DefaultOAuthBase+"）")
		oauthPrefix  = flag.String("oauth-prefix", "", "认证网关前缀（默认 "+mwauth.DefaultOAuthPrefix+"）")
		mwVersion    = flag.String("mw-version", "", "X-MW-Version（默认 "+mwauth.DefaultMWVersion+"）")
		authDir      = flag.String("auth-dir", "./auths", "凭证保存目录")
		waitSec      = flag.Int("wait", 57, "SIM 授权等待秒数")
		pollMs       = flag.Int("poll-ms", 2000, "SIM 轮询间隔毫秒")
	)
	flag.Parse()

	modes := 0
	for _, b := range []bool{*simMode, *smsMode, *passwordMode, *balanceMode} {
		if b {
			modes++
		}
	}
	if modes == 0 {
		*simMode = true
	} else if modes > 1 {
		fmt.Fprintln(os.Stderr, "一次只能选择 -sim / -sms / -password / -balance 之一")
		os.Exit(2)
	}

	client := mwauth.NewOAuthClient(mwauth.OAuthConfig{
		OAuthBase:   *oauthBase,
		OAuthPrefix: *oauthPrefix,
		Version:     *mwVersion,
	})
	ctx := context.Background()
	if *balanceMode {
		creds, lerr := mwauth.LoadDir(*authDir)
		if lerr != nil {
			fatal("读取凭证目录失败: %v", lerr)
		}
		if len(creds) == 0 {
			fatal("目录 %s 中没有可用凭证", *authDir)
		}
		for _, cr := range creds {
			tp, berr := client.FetchTokenPoint(ctx, cr.AccessTokenValue())
			if berr != nil {
				fmt.Printf("%s: 查询失败: %v\n", cr.ID, berr)
				continue
			}
			used := 0.0
			if tp.Used != nil {
				used = *tp.Used
			}
			fmt.Printf("%s: 剩余 %.4f / 总额 %.4f / 已用 %.4f\n", cr.ID, tp.Remain, tp.Total, used)
		}
		return
	}
	var (
		cred *mwauth.Credential
		err  error
	)
	switch {
	case *simMode:
		if strings.TrimSpace(*phone) == "" {
			fatal("缺少 -phone")
		}
		state, serr := client.SIMStart(ctx, *phone)
		if serr != nil {
			fatal("发起 SIM 授权失败: %v", serr)
		}
		fmt.Printf("已向 %s 推送登录授权，请在手机 App 中确认（最长等待 %ds）...\n", maskPhone(*phone), *waitSec)
		deadline := time.Now().Add(time.Duration(*waitSec) * time.Second)
		for {
			if time.Now().After(deadline) {
				fatal("等待超时：请在手机完成登录授权后重试")
			}
			var pending bool
			cred, pending, err = client.SIMResult(ctx, *phone, state)
			if err != nil {
				fatal("查询 SIM 授权结果失败: %v", err)
			}
			if !pending && cred != nil {
				break
			}
			time.Sleep(time.Duration(*pollMs) * time.Millisecond)
		}
	case *smsMode:
		if strings.TrimSpace(*phone) == "" {
			fatal("缺少 -phone")
		}
		state, serr := client.SMSSend(ctx, *phone)
		if serr != nil {
			fatal("发送验证码失败: %v", serr)
		}
		codeVal := strings.TrimSpace(*code)
		if codeVal == "" {
			fmt.Printf("已向 %s 发送验证码，请输入: ", maskPhone(*phone))
			line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			codeVal = strings.TrimSpace(line)
		}
		if codeVal == "" {
			fatal("验证码为空")
		}
		cred, err = client.SMSVerify(ctx, *phone, state, codeVal)
		if err != nil {
			fatal("短信登录失败: %v", err)
		}
	case *passwordMode:
		if strings.TrimSpace(*user) == "" {
			fatal("缺少 -user")
		}
		pwd := strings.TrimSpace(os.Getenv("MW_PWD"))
		if pwd == "" {
			fatal("请通过环境变量 MW_PWD 提供密码")
		}
		cred, err = client.PasswordLogin(ctx, *user, pwd)
		if err != nil {
			fatal("账密登录失败: %v", err)
		}
	}
	if cred == nil {
		fatal("登录未返回凭证")
	}
	if err := safeID(cred.ID); err != nil {
		fatal("%v", err)
	}
	if err := cred.SaveCreates(*authDir); err != nil {
		fatal("保存凭证失败: %v", err)
	}
	fmt.Printf("登录成功：id=%s expires=%s 凭证已保存到 %s\n",
		cred.ID, time.UnixMilli(cred.ExpiresAtValue()).Format("2006-01-02 15:04"), filepath.Join(*authDir, "mw-"+cred.ID+".json"))
}

func maskPhone(p string) string {
	if len(p) >= 7 {
		return p[:3] + "***" + p[len(p)-4:]
	}
	return "***"
}

func safeID(id string) error {
	if id == "" || len(id) > 64 {
		return fmt.Errorf("非法账号 ID")
	}
	for _, c := range id {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return fmt.Errorf("账号 ID 含非法字符: %q", id)
		}
	}
	return nil
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
