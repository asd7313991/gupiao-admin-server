package customerservice

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"
)

const HTMLConfigKey = "customerServiceHTML"

type HTMLFile struct {
	Filename string `json:"filename"`
	Content  string `json:"content"`
}

func (file HTMLFile) Validate() error {
	if file == (HTMLFile{}) {
		return nil
	}
	name := strings.ToLower(file.Filename)
	if len(name) > 200 || strings.ContainsAny(name, `/\`) || strings.ContainsFunc(name, unicode.IsControl) ||
		(!strings.HasSuffix(name, ".html") && !strings.HasSuffix(name, ".htm")) {
		return errors.New("请选择有效的 HTML 文件名")
	}
	if len(file.Content) > 256*1024 || !utf8.ValidString(file.Content) || strings.ContainsRune(file.Content, 0) ||
		http.DetectContentType([]byte(strings.TrimSpace(strings.TrimPrefix(file.Content, "\ufeff")))) != "text/html; charset=utf-8" {
		return errors.New("客服文件须为不超过 256 KB 的有效 UTF-8 HTML")
	}
	return nil
}

func HTMLFromConfig(content string) (HTMLFile, error) {
	root, _, err := parseConfig(content)
	if err != nil {
		return HTMLFile{}, err
	}
	var file HTMLFile
	if raw, ok := root[HTMLConfigKey]; ok {
		if err := json.Unmarshal(raw, &file); err != nil {
			return HTMLFile{}, err
		}
	}
	return file, file.Validate()
}

func WithHTML(content string, file HTMLFile) (string, error) {
	if err := file.Validate(); err != nil {
		return "", err
	}
	root, _, err := parseConfig(content)
	if err != nil {
		return "", err
	}
	if file == (HTMLFile{}) {
		delete(root, HTMLConfigKey)
	} else {
		root[HTMLConfigKey], err = json.Marshal(file)
		if err != nil {
			return "", err
		}
	}
	result, err := json.Marshal(root)
	return string(result), err
}
