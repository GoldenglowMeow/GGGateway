package gateway

import (
	"strconv"
	"strings"
)

func statelessPart(value any) (M, error) {
	item := obj(value)
	kind := str(item["type"])
	switch kind {
	case "", "text", "input_text", "output_text", "summary_text", "reasoning_text", "refusal":
		text, ok := value.(string)
		if !ok {
			text, ok = field(item, "text", "refusal").(string)
		}
		if !ok {
			return nil, fail(400, "缺少文本内容")
		}
		if text == "" {
			return nil, nil
		}
		return M{"text": text}, nil
	case "input_image", "image_url", "input_audio":
		// Share the existing data URL parser. Slicing the original string
		// avoids allocating another copy of a potentially large image.
		if kind == "input_audio" && item["input_audio"] == nil {
			item = M{"type": kind, "input_audio": item}
		}
		parts, err := openAIParts(A{item})
		if err != nil {
			return nil, err
		}
		if len(parts) == 0 {
			return nil, fail(400, "input_audio 需要 Base64 音频数据")
		}
		return obj(parts[0]), nil
	case "input_file", "image_generation_call", "image", "audio", "video", "document":
		return statelessMedia(item, kind)
	case "item_reference":
		return nil, fail(400, "无状态请求不支持 item_reference，请传入完整条目")
	default:
		return nil, fail(400, "不支持的输入类型 "+kind)
	}
}

func statelessMedia(item M, kind string) (M, error) {
	mime := str(field(item, "mime_type", "mimeType"))
	data := str(field(item, "data", "file_data", "result"))
	uri := str(field(item, "uri", "file_url"))
	part := M{}
	if data == "" && strings.HasPrefix(uri, "data:") {
		data, uri = uri, ""
	}
	switch {
	case data != "":
		inlineType, payload, ok := splitInlinePayload(data)
		if !ok {
			return nil, fail(400, "请使用有效的 Base64 数据或 data URL 传入媒体")
		}
		mime = or(inlineType, strings.TrimSpace(mime))
		if mime == "" {
			switch kind {
			case "image", "image_generation_call":
				mime = "image/" + or(str(item["output_format"]), "png")
			case "audio":
				mime = "audio/" + or(strings.ToLower(strings.TrimSpace(str(item["format"]))), "wav")
			case "video":
				mime = "video/mp4"
			case "document":
				mime = "application/pdf"
			case "input_file":
				mime = "application/octet-stream"
				if strings.HasSuffix(strings.ToLower(str(item["filename"])), ".pdf") {
					mime = "application/pdf"
				}
			}
		}
		if kind == "audio" && !strings.Contains(mime, ";") {
			if rate := number(item["sample_rate"]); rate > 0 {
				mime += ";rate=" + strconv.FormatInt(rate, 10)
			}
			if channels := number(item["channels"]); channels > 0 {
				mime += ";channels=" + strconv.FormatInt(channels, 10)
			}
		}
		part["inlineData"] = M{"mimeType": mime, "data": payload}
	case kind == "video" && isSupportedFileURI(uri):
		part["fileData"] = M{"mimeType": "video/*", "fileUri": uri}
	default:
		return nil, fail(400, kind+" 需要 Base64 数据，不支持外部链接或文件 ID")
	}
	if resolution := item["resolution"]; resolution != nil {
		part["mediaResolution"] = resolution
	}
	if processing := obj(item["processing"]); processing != nil {
		switch kind {
		case "audio", "video":
			part[kind+"Metadata"] = processing
		case "document":
			for key, dst := range map[string]string{"page_options": "documentMetadata", "spreadsheet_options": "spreadsheetMetadata"} {
				if options := obj(processing[key]); options != nil {
					part[dst] = options
				}
			}
		}
	}
	return part, nil
}
