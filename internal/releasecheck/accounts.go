// Package releasecheck 识别微信第三方平台全网发布专用测试号。
package releasecheck

type Account struct {
	UserName string
	Official bool
}

// 微信「全网发布检测说明」中的五组公众号和小程序，按组排列。
var accounts = map[string]Account{
	"wx570bc396a51b8ff8": {"gh_3c884a361561", true},
	"wxd101a85aa106f53e": {"gh_8dad206e9538", false},
	"wx9252c5e0bb1836fc": {"gh_c0f28a78b318", true},
	"wxc39235c15087f6f3": {"gh_905ae9d01059", false},
	"wx8e1097c5bc82cde9": {"gh_3f222ed8d140", true},
	"wx7720d01d4b2a4500": {"gh_393666f1fdf4", false},
	"wx14550af28c71a144": {"gh_26128078e9ab", true},
	"wx05d483572dcd5d8b": {"gh_39abb5d4e1b7", false},
	"wxa35b9c23cfe664eb": {"gh_2b3713f184a6", true},
	"wx5910277cae6fd970": {"gh_7818dcb60240", false},
}

func Lookup(appID string) (Account, bool) {
	a, ok := accounts[appID]
	return a, ok
}

// IsTestUser 防止专用号密文被投到普通账号路径后进入租户下游。
func IsTestUser(userName string) bool {
	for _, account := range accounts {
		if account.UserName == userName {
			return true
		}
	}
	return false
}
