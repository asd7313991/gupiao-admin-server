package verificationmaterial

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func NormalizeFace(data []byte) ([]byte, error) {
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (format != "jpeg" && format != "png") {
		return nil, fmt.Errorf("正脸照片必须是有效的JPEG或PNG图片")
	}
	if config.Width < 160 || config.Height < 160 || config.Width > 4096 || config.Height > 4096 || config.Width*config.Height > 12_000_000 {
		return nil, fmt.Errorf("正脸照片尺寸应不小于160像素且不超过4096像素，总像素不超过1200万")
	}
	photo, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("正脸照片内容无法读取，请重新拍摄")
	}
	var output bytes.Buffer
	if err := jpeg.Encode(&output, photo, &jpeg.Options{Quality: 90}); err != nil {
		return nil, fmt.Errorf("正脸照片转换失败，请重新拍摄")
	}
	if output.Len() > 2*1024*1024 {
		return nil, fmt.Errorf("正脸照片转换后超过2MB，请降低拍摄分辨率后重试")
	}
	return output.Bytes(), nil
}

func CheckFace(root, path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("请先拍摄并上传正脸照片")
	}
	directory, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("认证材料目录不可用")
	}
	if !strings.HasPrefix(filepath.Clean(path), filepath.Clean(directory)+string(os.PathSeparator)) {
		return fmt.Errorf("正脸照片路径无效，请重新拍摄")
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("无法读取正脸照片，请重新拍摄上传或联系管理员")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > 2*1024*1024 {
		return fmt.Errorf("正脸照片文件无效，请重新拍摄")
	}
	config, err := jpeg.DecodeConfig(file)
	if err != nil || config.Width < 160 || config.Height < 160 || config.Width > 4096 || config.Height > 4096 || config.Width*config.Height > 12_000_000 {
		return fmt.Errorf("正脸照片内容或尺寸无效，请重新拍摄")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("无法读取正脸照片，请重新拍摄")
	}
	if _, err := jpeg.Decode(file); err != nil {
		return fmt.Errorf("正脸照片损坏，请重新拍摄")
	}
	return nil
}
