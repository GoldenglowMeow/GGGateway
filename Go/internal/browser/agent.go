package browser

import (
	"context"
	"errors"
	"strings"
)

// Use one UA for the local document, its subframes and the Go HTTP client.
// Keep the installed version, OS, architecture and client hints. Older engines
// may have no UA Data API or may only expose low-entropy hints.
const agentInfo = `(async () => {
  const agent = navigator.userAgent;
  const hints = navigator.userAgentData;
  if (!hints) return { agent };
  let values = {};
  try {
    values = await hints.getHighEntropyValues([
      'architecture', 'bitness', 'fullVersionList', 'model',
      'platformVersion', 'uaFullVersion', 'wow64'
    ]);
  } catch {}
  return { agent, metadata: {
    brands: hints.brands, mobile: hints.mobile, platform: hints.platform,
    platformVersion: values.platformVersion || '', architecture: values.architecture || '',
    model: values.model || '', bitness: values.bitness,
    fullVersionList: values.fullVersionList, fullVersion: values.uaFullVersion,
    wow64: values.wow64
  }};
})()`

func normalizeAgent(raw string) string {
	return strings.ReplaceAll(raw, "HeadlessChrome/", "Chrome/")
}

func (t *tab) configureAgent(ctx context.Context) error {
	var info struct {
		Agent    string
		Metadata obj
	}
	if err := t.eval(ctx, agentInfo, &info); err != nil {
		return err
	}
	if !validAgent(info.Agent) {
		return errors.New("无法读取浏览器 User-Agent")
	}
	target := normalizeAgent(info.Agent)
	if target != info.Agent {
		params := obj{"userAgent": target}
		if info.Metadata != nil {
			for _, key := range []string{"brands", "fullVersionList"} {
				entries, _ := info.Metadata[key].([]any)
				for _, v := range entries {
					if item, ok := v.(obj); ok && item["brand"] == "HeadlessChrome" {
						item["brand"] = "Chrome"
					}
				}
			}
			params["userAgentMetadata"] = info.Metadata
		}
		if err := t.call(ctx, "Emulation.setUserAgentOverride", params, nil); err != nil {
			return err
		}
	}
	if err := t.eval(ctx, "navigator.userAgent", &t.ua); err != nil {
		return err
	}
	if t.ua != target {
		return errors.New("签名页面与上游请求的 User-Agent 不一致")
	}
	return nil
}
