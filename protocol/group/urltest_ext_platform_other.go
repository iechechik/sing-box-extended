//go:build with_urltest_ext && !unix

package group

import "github.com/sagernet/sing-box/log"

func warnDialStrikesPlatform(logger log.Logger) {
	logger.Warn("urltest: dial-failure strikes are disabled on this platform")
}
