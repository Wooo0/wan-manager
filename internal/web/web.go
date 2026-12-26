package web

import (
	"embed"
	"strings"
	"sync"
)

//go:embed index.html style.css js/*.js assets/*.svg
var content embed.FS

// IndexHTML 返回合并渲染后的完整页面：
// 骨架 index.html + style.css（CSS）+ js/core|dashboard|routing.js（按模块分文件的 JS），
// 全部由 embed 打进单二进制，无需外部资源与构建链。
var (
	indexHTMLOnce sync.Once
	indexHTMLData []byte
	indexHTMLErr  error
)

func IndexHTML() ([]byte, error) {
	indexHTMLOnce.Do(func() {
		skeleton, err := content.ReadFile("index.html")
		if err != nil {
			indexHTMLErr = err
			return
		}
		replace := func(marker string, file string, wrapScript bool) {
			if !strings.Contains(string(skeleton), marker) {
				return
			}
			data, err := content.ReadFile(file)
			if err != nil {
				indexHTMLErr = err
				return
			}
			replacement := string(data)
			if wrapScript {
				replacement = "<script>\n" + replacement + "\n</script>"
			}
			skeleton = []byte(strings.ReplaceAll(string(skeleton), marker, replacement))
		}
		css, err := content.ReadFile("style.css")
		if err != nil {
			indexHTMLErr = err
			return
		}
		skeleton = []byte(strings.ReplaceAll(string(skeleton), "{{STYLE}}", "<style>\n"+string(css)+"\n</style>"))
		for _, mod := range []string{"core", "dashboard", "routing", "openvpn"} {
			replace("{{JS_"+strings.ToUpper(mod)+"}}", "js/"+mod+".js", true)
		}
		indexHTMLData = skeleton
	})
	return indexHTMLData, indexHTMLErr
}

// GetISPSVG 返回运营商 SVG 内容，联通的改为红色
func GetISPSVG(isp string) string {
	filename := ""
	switch isp {
	case "电信":
		filename = "assets/电信.svg"
	case "联通":
		filename = "assets/联通.svg"
	case "移动":
		filename = "assets/移动.svg"
	default:
		return ""
	}

	data, err := content.ReadFile(filename)
	if err != nil {
		return ""
	}

	svg := string(data)

	// 联通的 SVG 是黑色的，改成红色
	if isp == "联通" {
		svg = strings.ReplaceAll(svg, "rgb(0,0,0)", "#cc0000")
	}

	return svg
}
