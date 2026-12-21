package mwauth

import "net/http/cookiejar"

func newCookieJar() (jar *cookiejar.Jar, err error) {
	return cookiejar.New(nil)
}
