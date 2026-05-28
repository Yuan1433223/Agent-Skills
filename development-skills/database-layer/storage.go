package data

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/aliyun/aliyun-oss-go-sdk/oss"
	"github.com/go-kratos/kratos-layout/internal/biz"
	"github.com/go-kratos/kratos/v2/log"
)

type storageRepo struct {
	data *Data
	log  *log.Helper
}

func NewStorageRepo(data *Data, logger log.Logger) biz.StorageRepo {
	return &storageRepo{data: data, log: log.NewHelper(logger)}
}

func (r *storageRepo) Upload(ctx context.Context, objectKey string, reader io.Reader, size int64, contentType string) (string, error) {
	buf, err := io.ReadAll(reader)
	if err != nil {
		return "", fmt.Errorf("read upload body: %w", err)
	}

	err = r.data.ossBucket.PutObject(objectKey, bytes.NewReader(buf),
		oss.ContentType(contentType),
		oss.ContentLength(int64(len(buf))),
	)
	if err != nil {
		return "", fmt.Errorf("oss put object: %w", err)
	}

	url := r.buildURL(objectKey)
	return url, nil
}

func (r *storageRepo) PresignedURL(ctx context.Context, objectKey string, expires time.Duration) (string, error) {
	return r.presignedURLWithProcess(ctx, objectKey, "", expires)
}

func (r *storageRepo) PresignedImageURL(ctx context.Context, objectKey string, expires time.Duration) (string, error) {
	// 阿里云 OSS 图片处理参数
	process := "image/resize,w_320"
	return r.presignedURLWithProcess(ctx, objectKey, process, expires)
}

func (r *storageRepo) PresignedVideoURL(ctx context.Context, objectKey string, expires time.Duration) (string, error) {
	// 阿里云 OSS 视频截帧参数
	process := "video/snapshot,t_1000,f_jpg,w_320,m_fast"
	return r.presignedURLWithProcess(ctx, objectKey, process, expires)
}

// presignedURLWithProcess 生成带 OSS 处理参数的预签名 URL
func (r *storageRepo) presignedURLWithProcess(ctx context.Context, objectKey, process string, expires time.Duration) (string, error) {
	expireSeconds := int64(expires.Seconds())

	var options []oss.Option
	if process != "" {
		options = append(options, oss.Process(process))
	}

	signedURL, err := r.data.ossBucket.SignURL(objectKey, oss.HTTPGet, expireSeconds, options...)
	if err != nil {
		return "", fmt.Errorf("oss sign url: %w", err)
	}

	return signedURL, nil
}

func (r *storageRepo) PresignedDownloadURL(ctx context.Context, objectKey string, filename string, expires time.Duration) (string, error) {
	expireSeconds := int64(expires.Seconds())
	disposition := fmt.Sprintf(`attachment; filename="%s"`, filename)

	signedURL, err := r.data.ossBucket.SignURL(objectKey, oss.HTTPGet, expireSeconds,
		oss.ResponseContentDisposition(disposition),
	)
	if err != nil {
		return "", fmt.Errorf("oss sign download url: %w", err)
	}
	return signedURL, nil
}

func (r *storageRepo) Delete(ctx context.Context, objectKey string) error {
	return r.data.ossBucket.DeleteObject(objectKey)
}

func (r *storageRepo) buildURL(objectKey string) string {
	cfg := r.data.s3Cfg
	if bucketURL := cfg.GetBucketUrl(); bucketURL != "" {
		return fmt.Sprintf("%s/%s", strings.TrimRight(bucketURL, "/"), objectKey)
	}
	scheme := "http"
	if cfg.GetUseSsl() {
		scheme = "https"
	}
	return fmt.Sprintf("%s://%s.%s/%s", scheme, cfg.GetBucket(), cfg.GetEndpoint(), objectKey)
}
