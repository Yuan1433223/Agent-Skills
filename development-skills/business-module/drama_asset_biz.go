package biz

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"time"
	"unicode/utf8"

	kratosErrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/shopspring/decimal"
	"golang.org/x/sync/semaphore"
)

// 资产图片生成状态
const (
	GenStatusPending    int8 = 1 // 待生成
	GenStatusGenerating int8 = 2 // 生成中
	GenStatusCompleted  int8 = 3 // 完成
	GenStatusFailed     int8 = 4 // 失败
	GenStatusQueued     int8 = 5 // 排队中（等待信号量）

	// GenTimeout 资产图片生成超时时间，超过此时间认为任务已中断，允许重新生成
	GenTimeout = 8 * time.Minute

	// MaxConcurrentImageGen 最大并发图片生成数
	MaxConcurrentImageGen = 5
	// SemaphoreAcquireTimeout 信号量获取超时（排队等待上限）
	SemaphoreAcquireTimeout = 30 * time.Minute

	dramaBillingLLMModelCode   = "doubao-seed-2-0-lite-260215"
	dramaBillingImageModelCode = "gemini-3.1-flash-image-preview"
	assetSubmitTimeout         = 30 * time.Second
)

// isAssetProcessing 检查资产是否正在处理中（排队中或生成中且未超时）
func isAssetProcessing(asset *ProjectAsset) bool {
	if asset.GenerationStatus == GenStatusQueued || asset.GenerationStatus == GenStatusGenerating {
		return time.Since(asset.UpdatedAt) < GenTimeout
	}
	return false
}

var (
	assetLLMReserveMin   = decimal.RequireFromString("0.020000")
	assetImageReserveMin = decimal.RequireFromString("0.080000")
)

// ProjectAsset 项目资产领域模型
type ProjectAsset struct {
	ID               int64
	ProjectID        int64
	ChapterID        *int64
	AssetType        int8 // 1角色 2场景 3道具
	Name             string
	Description      string
	ReferenceFileID  *int64
	ReferencePrompt  string
	ExtraInfo        map[string]interface{}
	GenerationStatus int8 // 1待生成 2生成中 3完成 4失败
	TaskID           *int64
	SortOrder        int32
	Status           int8 // 1正常
	ImageURL         string
	ThumbnailURL     string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// ExtractedAsset 大模型提取出的资产（未入库）
type ExtractedAsset struct {
	AssetType   int8 // 1角色 2场景 3道具
	Name        string
	Description string
	IsExisting  bool // 大模型标识：是否为已存在的资产
}

// ProjectAssetRepo 资产仓储接口
type ProjectAssetRepo interface {
	Create(ctx context.Context, asset *ProjectAsset) (*ProjectAsset, error)
	BatchCreate(ctx context.Context, assets []*ProjectAsset) ([]*ProjectAsset, error)
	Update(ctx context.Context, asset *ProjectAsset) error
	Delete(ctx context.Context, id int64) error
	DeleteByChapterAndType(ctx context.Context, projectID int64, chapterID int64, assetType int8) error
	FindByID(ctx context.Context, id int64) (*ProjectAsset, error)
	FindByIDs(ctx context.Context, ids []int64) ([]*ProjectAsset, error)
	List(ctx context.Context, projectID int64, assetType int8, chapterID int64, page, pageSize int) ([]*ProjectAsset, int32, error)
	ListAll(ctx context.Context, projectID int64) ([]*ProjectAsset, error)
	// ListAllByChapter 查询指定章节的全部资产（不分页），用于分镜生成
	ListAllByChapter(ctx context.Context, projectID int64, chapterID int64) ([]*ProjectAsset, error)
	// ListNamesBefore 查询指定项目中，章节序号小于 chapterNumber 的同类型资产名称
	ListNamesBefore(ctx context.Context, projectID int64, chapterNumber int32, assetType int8) ([]string, error)
	// ListNameAndIDsBefore 查询指定项目中，章节序号小于 chapterNumber 的同类型资产名称和ID映射
	ListNameAndIDsBefore(ctx context.Context, projectID int64, chapterNumber int32, assetType int8) (map[string]int64, error)
	UnlinkChapter(ctx context.Context, chapterID int64) error
	CountByChapter(ctx context.Context, chapterID int64) (total int32, generated int32, err error)
	CountByProject(ctx context.Context, projectID int64) (int32, error)
	DeleteByProject(ctx context.Context, projectID int64) error
	// FindAllGenerating 查询所有生成中的资产（用于服务启动恢复）
	FindAllGenerating(ctx context.Context) ([]*ProjectAsset, error)
}

// AssetGenerateResult 资产生成提交结果
type AssetGenerateResult struct {
	AssetID int64
	TaskID  int64
	Name    string
}

// SkippedAsset 批量生成时跳过的资产
type SkippedAsset struct {
	AssetID int64
	Name    string
	Reason  string // generating, insufficient_balance, task_create_failed
}

// BatchGenerateResult 批量生成结果
type BatchGenerateResult struct {
	Success []*AssetGenerateResult
	Skipped []*SkippedAsset
}

// ProjectAssetUsecase 资产业务用例
type ProjectAssetUsecase struct {
	repo         ProjectAssetRepo
	projectRepo  AgentProjectRepo
	chapterRepo  ProjectChapterRepo
	taskRepo     TaskRepo
	styleRepo    DramaStyleRepo
	modelRepo    ModelRepo
	dramaAI      DramaAI
	fileUC       *FileUsecase
	msgRepo      MessageRepo
	billingUc    *BillingUsecase
	userWorkRepo UserWorkRepo
	genSem       *semaphore.Weighted // 图片生成并发信号量
	log          *log.Helper
}

func NewProjectAssetUsecase(repo ProjectAssetRepo, projectRepo AgentProjectRepo, chapterRepo ProjectChapterRepo, taskRepo TaskRepo, styleRepo DramaStyleRepo, modelRepo ModelRepo, dramaAI DramaAI, fileUC *FileUsecase, msgRepo MessageRepo, billingUc *BillingUsecase, userWorkRepo UserWorkRepo, logger log.Logger) *ProjectAssetUsecase {
	return &ProjectAssetUsecase{repo: repo, projectRepo: projectRepo, chapterRepo: chapterRepo, taskRepo: taskRepo, styleRepo: styleRepo, modelRepo: modelRepo, dramaAI: dramaAI, fileUC: fileUC, msgRepo: msgRepo, billingUc: billingUc, userWorkRepo: userWorkRepo, genSem: semaphore.NewWeighted(MaxConcurrentImageGen), log: log.NewHelper(logger)}
}

type assetBillingHold struct {
	holdTxID      int64
	estimatedCost decimal.Decimal // 预扣金额（含安全边际）
	baseCost      decimal.Decimal // 基础估算成本（未膨胀，用于 fallback 扣费）
	description   string
	usageTaskType int8
}

type assetBillingPlan struct {
	extractHold *assetBillingHold
	promptHold  *assetBillingHold
	imageHold   *assetBillingHold
}

// checkProjectOwner 校验项目归属
func (uc *ProjectAssetUsecase) checkProjectOwner(ctx context.Context, projectID int64, userID int64) error {
	project, err := uc.projectRepo.FindByID(ctx, projectID)
	if err != nil {
		return kratosErrors.BadRequest("INVALID_PARAM", "项目不存在")
	}
	if project.UserID != userID {
		return kratosErrors.Forbidden("FORBIDDEN", "无权操作该项目")
	}
	return nil
}

// checkAssetOwner 通过资产ID校验项目归属，返回资产信息
func (uc *ProjectAssetUsecase) checkAssetOwner(ctx context.Context, assetID int64, userID int64) (*ProjectAsset, error) {
	asset, err := uc.repo.FindByID(ctx, assetID)
	if err != nil {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "资产不存在")
	}
	if err := uc.checkProjectOwner(ctx, asset.ProjectID, userID); err != nil {
		return nil, err
	}
	return asset, nil
}

func newAssetSubmitContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), assetSubmitTimeout)
}

func (uc *ProjectAssetUsecase) selectDramaBillingChannel(ctx context.Context, presetModelCode string, modelType int8) (*ModelGroupChannel, error) {
	if presetModelCode != "" {
		model, err := uc.modelRepo.FindByCode(ctx, presetModelCode)
		if err == nil {
			channel, err := SelectGroupChannel(ctx, uc.billingUc.chanRepo, model.ID, 0)
			if err == nil {
				return channel, nil
			}
		}
	}

	model, err := uc.modelRepo.FindFirstByType(ctx, modelType)
	if err != nil {
		return nil, err
	}
	return SelectGroupChannel(ctx, uc.billingUc.chanRepo, model.ID, 0)
}

func estimateTextTokens(text string) int32 {
	if text == "" {
		return 0
	}
	chars := utf8.RuneCountInString(text)
	tokens := chars / 4
	if chars%4 != 0 {
		tokens++
	}
	if tokens <= 0 {
		tokens = 1
	}
	return int32(tokens)
}

// reserveMargin 预扣安全边际倍率（1.3 = 30% 缓冲，覆盖 token 估算误差）
var reserveMargin = decimal.NewFromFloat(1.3)

func applyReserveFloor(cost decimal.Decimal, minCost decimal.Decimal) decimal.Decimal {
	if cost.LessThanOrEqual(decimal.Zero) {
		return minCost
	}
	withMargin := cost.Mul(reserveMargin)
	if withMargin.LessThan(minCost) {
		return minCost
	}
	return withMargin
}

func (uc *ProjectAssetUsecase) estimateTextReserveCost(ctx context.Context, systemPrompt string, userContent string, completionTokens int32) (reserveCost, baseCost decimal.Decimal) {
	channel, err := uc.selectDramaBillingChannel(ctx, dramaBillingLLMModelCode, 1)
	if err != nil {
		uc.log.Warnf("estimateTextReserveCost select channel failed: %v", err)
		return assetLLMReserveMin, assetLLMReserveMin
	}

	promptTokens := estimateTextTokens(systemPrompt) + estimateTextTokens(userContent) + 256
	cost := CalcGroupCost(channel, TokenUsage{
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
	}, 0)
	return applyReserveFloor(cost, assetLLMReserveMin), cost
}

func (uc *ProjectAssetUsecase) estimateImageReserveCost(ctx context.Context, prompt string) (reserveCost, baseCost decimal.Decimal) {
	channel, err := uc.selectDramaBillingChannel(ctx, dramaBillingImageModelCode, 2)
	if err != nil {
		uc.log.Warnf("estimateImageReserveCost select channel failed: %v", err)
		return assetImageReserveMin, assetImageReserveMin
	}

	var cost decimal.Decimal
	switch channel.BillingType {
	case 2:
		cost = channel.FixedPrice
	case 3:
		cost = channel.FixedPrice
	default:
		promptTokens := estimateTextTokens(prompt) + 512
		cost = CalcGroupCost(channel, TokenUsage{
			PromptTokens:     promptTokens,
			CompletionTokens: 4096,
		}, 0)
	}
	return applyReserveFloor(cost, assetImageReserveMin), cost
}

func (uc *ProjectAssetUsecase) calculateUsageCost(ctx context.Context, usage *LLMUsage) (decimal.Decimal, int8, error) {
	if usage == nil {
		return decimal.Zero, 0, nil
	}
	channels, err := uc.billingUc.chanRepo.FindByGroupIDs(ctx, []int64{usage.GroupID})
	if err != nil {
		return decimal.Zero, 0, err
	}
	if len(channels) == 0 {
		return decimal.Zero, 0, fmt.Errorf("group %d channel not found", usage.GroupID)
	}
	cost := CalcGroupCost(channels[0], TokenUsage{
		PromptTokens:     usage.InputTokens,
		CompletionTokens: usage.OutputTokens,
	}, 0)
	return cost, channels[0].BillingType, nil
}

func (uc *ProjectAssetUsecase) calculateImageCost(ctx context.Context, image *GeneratedImage) (decimal.Decimal, int8, error) {
	if image == nil {
		return decimal.Zero, 0, nil
	}
	channels, err := uc.billingUc.chanRepo.FindByGroupIDs(ctx, []int64{image.GroupID})
	if err != nil {
		return decimal.Zero, 0, err
	}
	if len(channels) == 0 {
		return decimal.Zero, 0, fmt.Errorf("group %d channel not found", image.GroupID)
	}
	promptTokens := int32(image.TotalTokens - image.OutputTokens)
	if promptTokens < 0 {
		promptTokens = 0
	}
	cost := CalcGroupCost(channels[0], TokenUsage{
		PromptTokens:     promptTokens,
		CompletionTokens: int32(image.OutputTokens),
	}, 0)
	return cost, channels[0].BillingType, nil
}

func (uc *ProjectAssetUsecase) createBillingHold(ctx context.Context, userID int64, reserveCost decimal.Decimal, baseCost decimal.Decimal, description string, usageTaskType int8) (*assetBillingHold, error) {
	holdTxID, err := uc.billingUc.PreDeduct(ctx, userID, reserveCost, nil, description)
	if err != nil {
		return nil, err
	}
	return &assetBillingHold{
		holdTxID:      holdTxID,
		estimatedCost: reserveCost,
		baseCost:      baseCost,
		description:   description,
		usageTaskType: usageTaskType,
	}, nil
}

func (uc *ProjectAssetUsecase) cancelBillingHold(ctx context.Context, hold *assetBillingHold) {
	if hold == nil || hold.holdTxID == 0 {
		return
	}
	if err := uc.billingUc.CancelPreDeduct(ctx, hold.holdTxID); err != nil {
		uc.log.Errorf("cancelBillingHold failed: holdTxID=%d, desc=%s, err=%v", hold.holdTxID, hold.description, err)
	}
}

func (uc *ProjectAssetUsecase) cancelBillingPlan(ctx context.Context, plan *assetBillingPlan) {
	if plan == nil {
		return
	}
	uc.cancelBillingHold(ctx, plan.extractHold)
	uc.cancelBillingHold(ctx, plan.promptHold)
	uc.cancelBillingHold(ctx, plan.imageHold)
}

func billingHoldBaseCost(hold *assetBillingHold) decimal.Decimal {
	if hold == nil {
		return decimal.Zero
	}
	return hold.baseCost
}

func (uc *ProjectAssetUsecase) bindBillingPlanTask(ctx context.Context, plan *assetBillingPlan, taskID int64) {
	if plan == nil {
		return
	}

	for _, hold := range []*assetBillingHold{plan.extractHold, plan.promptHold, plan.imageHold} {
		if hold == nil || hold.holdTxID == 0 {
			continue
		}
		if err := uc.billingUc.txRepo.UpdateTaskID(ctx, hold.holdTxID, taskID); err != nil {
			uc.log.Errorf("bindBillingPlanTask failed: holdTxID=%d, taskID=%d, err=%v", hold.holdTxID, taskID, err)
		}
	}
}

func (uc *ProjectAssetUsecase) confirmUsageBillingHold(ctx context.Context, userID int64, taskID int64, hold *assetBillingHold, usage *LLMUsage, fallbackCost decimal.Decimal) {
	if hold == nil || hold.holdTxID == 0 || usage == nil {
		return
	}
	actualCost, billingType, err := uc.calculateUsageCost(ctx, usage)
	if err != nil {
		uc.log.Warnf("confirmUsageBillingHold fallback to reserve: holdTxID=%d, err=%v", hold.holdTxID, err)
		actualCost = fallbackCost
	}
	if actualCost.LessThanOrEqual(decimal.Zero) {
		actualCost = fallbackCost
	}
	if err := uc.billingUc.ConfirmPreDeduct(ctx, hold.holdTxID, actualCost, &UsageRecord{
		UserID:       userID,
		ModelID:      usage.ModelID,
		GroupID:      usage.GroupID,
		ChannelID:    usage.ChannelID,
		TaskID:       &taskID,
		TaskType:     hold.usageTaskType,
		Cost:         actualCost,
		CostType:     BillingTypeToCostType(billingType),
		InputTokens:  usage.InputTokens,
		OutputTokens: usage.OutputTokens,
	}); err != nil {
		uc.log.Errorf("confirmUsageBillingHold failed: holdTxID=%d, err=%v", hold.holdTxID, err)
	}
}

func (uc *ProjectAssetUsecase) confirmImageBillingHold(ctx context.Context, userID int64, taskID int64, hold *assetBillingHold, image *GeneratedImage, fallbackCost decimal.Decimal) {
	if hold == nil || hold.holdTxID == 0 || image == nil {
		return
	}
	actualCost, billingType, err := uc.calculateImageCost(ctx, image)
	if err != nil {
		uc.log.Warnf("confirmImageBillingHold fallback to reserve: holdTxID=%d, err=%v", hold.holdTxID, err)
		actualCost = fallbackCost
	}
	if actualCost.LessThanOrEqual(decimal.Zero) {
		actualCost = fallbackCost
	}
	promptTokens := int32(image.TotalTokens - image.OutputTokens)
	if promptTokens < 0 {
		promptTokens = 0
	}
	if err := uc.billingUc.ConfirmPreDeduct(ctx, hold.holdTxID, actualCost, &UsageRecord{
		UserID:       userID,
		ModelID:      image.ModelID,
		GroupID:      image.GroupID,
		ChannelID:    image.ChannelID,
		TaskID:       &taskID,
		TaskType:     hold.usageTaskType,
		Cost:         actualCost,
		CostType:     BillingTypeToCostType(billingType),
		InputTokens:  promptTokens,
		OutputTokens: int32(image.OutputTokens),
	}); err != nil {
		uc.log.Errorf("confirmImageBillingHold failed: holdTxID=%d, err=%v", hold.holdTxID, err)
	}
}

func (uc *ProjectAssetUsecase) prepareAssetImageBillingPlan(ctx context.Context, userID int64, projectID int64, assetType int8, name string, description string) (*assetBillingPlan, error) {
	systemPrompt, err := LoadPrompt("asset_draw_prompt.md", nil)
	if err != nil {
		return nil, err
	}
	promptUserContent := fmt.Sprintf("类型：%s\n名称：%s\n描述：%s", AssetTypeLabel(assetType), name, description)

	stylePrompt := uc.getProjectStylePrompt(ctx, projectID, userID)
	imagePromptReserve := description
	if stylePrompt != "" {
		imagePromptReserve += ", " + stylePrompt
	}

	promptReserve, promptBase := uc.estimateTextReserveCost(ctx, systemPrompt, promptUserContent, 1024)
	promptHold, err := uc.createBillingHold(ctx, userID, promptReserve, promptBase, "绘画提示词生成预扣", UsageTaskTypeChat)
	if err != nil {
		return nil, err
	}

	imageReserve, imageBase := uc.estimateImageReserveCost(ctx, imagePromptReserve)
	imageHold, err := uc.createBillingHold(ctx, userID, imageReserve, imageBase, "资产图片生成预扣", UsageTaskTypeImage)
	if err != nil {
		uc.cancelBillingHold(ctx, promptHold)
		return nil, err
	}

	return &assetBillingPlan{
		promptHold: promptHold,
		imageHold:  imageHold,
	}, nil
}

func assetExtractPromptFile(assetType int8) string {
	switch assetType {
	case 1:
		return "asset_extract_character.md"
	case 2:
		return "asset_extract_scene.md"
	case 3:
		return "asset_extract_prop.md"
	default:
		return "asset_extract_character.md"
	}
}

func (uc *ProjectAssetUsecase) prepareAIGenerateBillingPlan(ctx context.Context, userID int64, projectID int64, assetType int8, name string, description string, hasReferenceImage bool) (*assetBillingPlan, error) {
	extractPrompt, err := LoadPrompt(assetExtractPromptFile(assetType), map[string]any{
		"ProjectInfo":   "",
		"ExistingNames": "",
	})
	if err != nil {
		return nil, err
	}
	extractUserContent := fmt.Sprintf("名称：%s\n描述：%s", name, description)

	extractReserve, extractBase := uc.estimateTextReserveCost(ctx, extractPrompt, extractUserContent, 1024)
	extractHold, err := uc.createBillingHold(ctx, userID, extractReserve, extractBase, "资产描述丰富化预扣", UsageTaskTypeChat)
	if err != nil {
		return nil, err
	}

	plan := &assetBillingPlan{extractHold: extractHold}
	if hasReferenceImage {
		return plan, nil
	}

	imagePlan, err := uc.prepareAssetImageBillingPlan(ctx, userID, projectID, assetType, name, description)
	if err != nil {
		uc.cancelBillingHold(ctx, extractHold)
		return nil, err
	}
	plan.promptHold = imagePlan.promptHold
	plan.imageHold = imagePlan.imageHold
	return plan, nil
}

// transferImageToOSS 下载远程图片并转存到项目OSS，返回持久化URL和文件ID
func (uc *ProjectAssetUsecase) transferImageToOSS(_ context.Context, imageURL string, userID int64) (*UploadResult, error) {
	// 使用独立context，避免原始请求context因AI生图耗时而超时
	dlCtx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(dlCtx, "GET", imageURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create download request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download image failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download image returned status %d", resp.StatusCode)
	}

	// 从URL路径推断文件名（去掉查询参数），兜底使用 ai_generated.png
	filename := "ai_generated.png"
	if u, err := url.Parse(imageURL); err == nil {
		if base := path.Base(u.Path); base != "" && base != "." && base != "/" {
			filename = base
		}
	}

	// 读取全部图片数据并压缩为 JPEG
	rawData, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read image body: %w", err)
	}
	compressed, compFilename, compMime, err := compressImage(rawData, filename, 80)
	if err != nil {
		return nil, fmt.Errorf("compress image: %w", err)
	}

	result, err := uc.fileUC.Upload(dlCtx, bytes.NewReader(compressed), int64(len(compressed)), compFilename, compMime, userID)
	if err != nil {
		return nil, fmt.Errorf("upload to OSS failed: %w", err)
	}
	return result, nil
}

// transferGeneratedImageToOSS 将 AI 生成的图片转存到 OSS（自动处理 URL 和 base64 两种格式）
func (uc *ProjectAssetUsecase) transferGeneratedImageToOSS(ctx context.Context, image *GeneratedImage, userID int64) (*UploadResult, error) {
	if image.B64JSON != "" {
		return uc.transferBase64ImageToOSS(ctx, image.B64JSON, image.MimeType, userID)
	}
	return uc.transferImageToOSS(ctx, image.URL, userID)
}

// transferBase64ImageToOSS 将 base64 编码的图片数据上传到 OSS
func (uc *ProjectAssetUsecase) transferBase64ImageToOSS(_ context.Context, b64Data string, mimeType string, userID int64) (*UploadResult, error) {
	data, err := base64.StdEncoding.DecodeString(b64Data)
	if err != nil {
		return nil, fmt.Errorf("decode base64 image: %w", err)
	}

	if mimeType == "" {
		mimeType = "image/png"
	}

	// 根据 MIME 类型推断原始文件扩展名
	ext := ".png"
	switch mimeType {
	case "image/jpeg":
		ext = ".jpg"
	case "image/webp":
		ext = ".webp"
	case "image/gif":
		ext = ".gif"
	}
	filename := "ai_generated" + ext

	// 压缩为 JPEG
	compressed, compFilename, compMime, compErr := compressImage(data, filename, 80)
	if compErr != nil {
		return nil, fmt.Errorf("compress base64 image: %w", compErr)
	}

	uploadCtx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	result, err := uc.fileUC.Upload(uploadCtx, bytes.NewReader(compressed), int64(len(compressed)), compFilename, compMime, userID)
	if err != nil {
		return nil, fmt.Errorf("upload base64 image to OSS failed: %w", err)
	}
	return result, nil
}
func (uc *ProjectAssetUsecase) OptimizePrompt(ctx context.Context, prompt string, referenceImageURL string, userID int64) (string, error) {
	result, usage, err := uc.dramaAI.OptimizePrompt(ctx, prompt, referenceImageURL)
	if err != nil {
		return "", err
	}
	// 记录用量 + 扣款
	uc.billingUc.SettlePostUsageForLLM(ctx, userID, usage, "提示词优化")
	return result, nil
}

// CreateAsset 创建资产
func (uc *ProjectAssetUsecase) CreateAsset(ctx context.Context, asset *ProjectAsset, userID int64) (*ProjectAsset, error) {
	if err := uc.checkProjectOwner(ctx, asset.ProjectID, userID); err != nil {
		return nil, err
	}
	// 校验章节是否存在且属于该项目
	if asset.ChapterID != nil && *asset.ChapterID > 0 {
		chapter, err := uc.chapterRepo.FindByID(ctx, *asset.ChapterID)
		if err != nil {
			return nil, kratosErrors.BadRequest("INVALID_PARAM", "章节不存在")
		}
		if chapter.ProjectID != asset.ProjectID {
			return nil, kratosErrors.BadRequest("INVALID_PARAM", "章节不属于该项目")
		}
	}
	asset.Status = 1
	if asset.GenerationStatus == 0 {
		if asset.ReferenceFileID != nil && *asset.ReferenceFileID > 0 {
			asset.GenerationStatus = GenStatusCompleted // 用户已上传图片，标记为已生成
		} else {
			asset.GenerationStatus = GenStatusPending // 无图片，待生成
		}
	}
	return uc.repo.Create(ctx, asset)
}

// UpdateAsset 更新资产
func (uc *ProjectAssetUsecase) UpdateAsset(ctx context.Context, asset *ProjectAsset, userID int64) error {
	if _, err := uc.checkAssetOwner(ctx, asset.ID, userID); err != nil {
		return err
	}
	return uc.repo.Update(ctx, asset)
}

// UpdateAssetWithMode 更新资产（带模式）
// mode: 0-仅修改描述 1-重新生成图片 2-微调（以当前图片为参考重新生成）
func (uc *ProjectAssetUsecase) UpdateAssetWithMode(ctx context.Context, id int64, name string, description string, mode int8, userID int64) (*AssetGenerateResult, error) {
	asset, err := uc.checkAssetOwner(ctx, id, userID)
	if err != nil {
		return nil, err
	}

	// 更新名称和描述
	updateFields := &ProjectAsset{ID: id, Name: name, Description: description}
	if err := uc.repo.Update(ctx, updateFields); err != nil {
		return nil, err
	}

	// 用传入的值更新内存中的 asset 对象，供后续生成使用
	if name != "" {
		asset.Name = name
	}
	if description != "" {
		asset.Description = description
	}

	// mode=0 仅修改描述，不生成图片
	if mode == 0 {
		return &AssetGenerateResult{AssetID: id}, nil
	}

	// mode=1 或 mode=2 需要生成图片
	if isAssetProcessing(asset) {
		return nil, kratosErrors.BadRequest("GENERATING", "该资产正在处理中，请勿重复提交")
	}

	// 微调模式需要当前图片URL
	var referenceImageURL string
	if mode == 2 {
		if asset.ImageURL == "" {
			return nil, kratosErrors.BadRequest("INVALID_PARAM", "微调模式需要资产已有图片")
		}
		referenceImageURL = asset.ImageURL
	}

	submitCtx, submitCancel := newAssetSubmitContext()
	defer submitCancel()

	billingPlan, err := uc.prepareAssetImageBillingPlan(submitCtx, userID, asset.ProjectID, asset.AssetType, asset.Name, asset.Description)
	if err != nil {
		return nil, err
	}

	dbCtx := submitCtx

	// 创建 Task 记录
	task := &Task{
		UserID:   userID,
		TaskType: 1,
		TaskKey:  fmt.Sprintf("asset-%d-%d", id, time.Now().UnixMilli()),
		InputParams: map[string]interface{}{
			"asset_id":   id,
			"asset_name": asset.Name,
			"mode":       mode,
		},
		Quantity:   1,
		MaxRetries: 3,
		Status:     1,
	}
	task, err = uc.taskRepo.Create(dbCtx, task)
	if err != nil {
		uc.cancelBillingPlan(dbCtx, billingPlan)
		return nil, err
	}
	uc.bindBillingPlanTask(dbCtx, billingPlan, task.ID)

	_ = uc.repo.Update(dbCtx, &ProjectAsset{
		ID:               id,
		TaskID:           &task.ID,
		GenerationStatus: GenStatusQueued,
		ReferencePrompt:  " ",
	})

	go uc.executeAssetImageGenerationWithRef(asset, task.ID, userID, referenceImageURL, billingPlan)

	return &AssetGenerateResult{
		AssetID: id,
		TaskID:  task.ID,
	}, nil
}

// DeleteAsset 删除资产（软删除）
func (uc *ProjectAssetUsecase) DeleteAsset(ctx context.Context, id int64, userID int64) error {
	if _, err := uc.checkAssetOwner(ctx, id, userID); err != nil {
		return err
	}
	return uc.repo.Delete(ctx, id)
}

// GetAsset 获取资产详情
func (uc *ProjectAssetUsecase) GetAsset(ctx context.Context, id int64, userID int64) (*ProjectAsset, error) {
	return uc.checkAssetOwner(ctx, id, userID)
}

// ListAssets 资产列表
func (uc *ProjectAssetUsecase) ListAssets(ctx context.Context, projectID int64, userID int64, assetType int8, chapterID int64, page, pageSize int) ([]*ProjectAsset, int32, error) {
	if err := uc.checkProjectOwner(ctx, projectID, userID); err != nil {
		return nil, 0, err
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if page <= 0 {
		page = 1
	}
	return uc.repo.List(ctx, projectID, assetType, chapterID, page, pageSize)
}

// ExtractResult 资产提取结果
type ExtractResult struct {
	ChapterID     int64
	ExtractStatus int8
}

// ExtractAssets 从章节内容中提取所有类型的资产，异步执行
func (uc *ProjectAssetUsecase) ExtractAssets(ctx context.Context, projectID int64, chapterID int64, userID int64) (*ExtractResult, error) {
	if err := uc.checkProjectOwner(ctx, projectID, userID); err != nil {
		return nil, err
	}

	// 获取项目信息，用于给大模型提供作品背景
	project, err := uc.projectRepo.FindByID(ctx, projectID)
	if err != nil {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "项目不存在")
	}
	projectInfo := uc.buildProjectInfo(project)

	// 校验章节是否存在
	chapter, err := uc.chapterRepo.FindByID(ctx, chapterID)
	if err != nil {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "章节不存在")
	}
	if chapter.ProjectID != projectID {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "参数错误！章节不属于该项目")
	}
	if chapter.Content == "" {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "章节内容为空，无法提取资产")
	}

	// 检查是否允许提取
	if !chapter.CanExtract() {
		return nil, kratosErrors.BadRequest("EXTRACTING", "该章节正在提取资产中，请勿重复操作")
	}
	// 标记为提取中
	if err := uc.chapterRepo.UpdateExtractStatus(ctx, chapterID, ExtractStatusExtracting); err != nil {
		return nil, err
	}
	// 异步执行全量提取
	go uc.executeExtractAllAssets(chapter, projectInfo, userID)
	return &ExtractResult{
		ChapterID:     chapterID,
		ExtractStatus: ExtractStatusExtracting,
	}, nil
}

// doExtractAssets 执行单类型资产提取（同步），返回本章节中该类型所有出现的资产ID
func (uc *ProjectAssetUsecase) doExtractAssets(ctx context.Context, chapter *ProjectChapter, assetType int8, projectInfo string, userID int64) ([]int64, error) {
	// 查询项目中前面章节已提取的同类型资产名称，用于告知大模型
	existingNames, err := uc.collectExistingAssetNames(ctx, chapter.ProjectID, chapter.ChapterNumber, assetType)
	if err != nil {
		uc.log.Warnf("ExtractAssets collectExistingAssetNames failed: %v, proceeding without existing names", err)
		existingNames = nil
	}

	// 查询已有资产的名称→ID映射，用于匹配 is_existing 资产的 ID
	var nameIDMap map[string]int64
	if chapter.ChapterNumber > 1 {
		nameIDMap, err = uc.repo.ListNameAndIDsBefore(ctx, chapter.ProjectID, chapter.ChapterNumber, assetType)
		if err != nil {
			uc.log.Warnf("ExtractAssets ListNameAndIDsBefore failed: %v, proceeding without name-ID map", err)
			nameIDMap = nil
		}
	}

	// 调用大模型提取资产
	extracted, usage, err := uc.dramaAI.ExtractAssets(ctx, chapter.Content, assetType, projectInfo, existingNames)
	if err != nil {
		uc.log.Errorf("ExtractAssets AI failed: %v", err)
		return nil, err
	}

	// 记录用量 + 扣款
	uc.billingUc.SettlePostUsageForLLM(ctx, userID, usage, "资产提取")

	if len(extracted) == 0 {
		return nil, nil
	}

	// 分离已有资产和新资产
	var existingIDs []int64
	var newAssets []*ProjectAsset
	chapterID := chapter.ID
	for _, e := range extracted {
		if e.IsExisting {
			// 从 nameIDMap 按名称查找 ID
			if nameIDMap != nil {
				if id, ok := nameIDMap[e.Name]; ok {
					existingIDs = append(existingIDs, id)
				} else {
					uc.log.Warnf("ExtractAssets: is_existing asset %q not found in nameIDMap, skipping", e.Name)
				}
			}
		} else {
			newAssets = append(newAssets, &ProjectAsset{
				ProjectID:        chapter.ProjectID,
				ChapterID:        &chapterID,
				AssetType:        e.AssetType,
				Name:             e.Name,
				Description:      e.Description,
				Status:           1,
				GenerationStatus: 1, // 待生成
			})
		}
	}

	// 删除同章节同类型的旧资产，再批量写入新数据
	// LLM 调用耗时较长，原始 ctx 可能已超时，DB 操作使用独立 context
	dbCtx := context.Background()
	if err := uc.repo.DeleteByChapterAndType(dbCtx, chapter.ProjectID, chapterID, assetType); err != nil {
		uc.log.Errorf("ExtractAssets DeleteByChapterAndType failed: %v", err)
		return nil, err
	}

	var newIDs []int64
	if len(newAssets) > 0 {
		created, err := uc.repo.BatchCreate(dbCtx, newAssets)
		if err != nil {
			uc.log.Errorf("ExtractAssets BatchCreate failed: %v", err)
			return nil, err
		}
		for _, a := range created {
			newIDs = append(newIDs, a.ID)
		}
	}

	// 合并已有 ID + 新创建 ID
	allIDs := append(existingIDs, newIDs...)
	return allIDs, nil
}

// executeExtractAllAssets 异步执行全量资产提取（assetType=0 → 依次提取角色、场景、道具）
func (uc *ProjectAssetUsecase) executeExtractAllAssets(chapter *ProjectChapter, projectInfo string, userID int64) {
	defer func() {
		if r := recover(); r != nil {
			uc.log.Errorf("executeExtractAllAssets panic recovered: chapterID=%d, err=%v", chapter.ID, r)
			_ = uc.chapterRepo.UpdateExtractStatus(context.Background(), chapter.ID, ExtractStatusFailed)
		}
	}()

	ctx := context.Background()

	// 依次提取三种类型：1-角色 2-场景 3-道具，累积所有资产 ID
	var allAssetIDs []int64
	for _, at := range []int8{1, 2, 3} {
		ids, err := uc.doExtractAssets(ctx, chapter, at, projectInfo, userID)
		if err != nil {
			uc.log.Errorf("executeExtractAllAssets failed: chapterID=%d, assetType=%d, err=%v", chapter.ID, at, err)
			_ = uc.chapterRepo.UpdateExtractStatus(ctx, chapter.ID, ExtractStatusFailed)
			return
		}
		allAssetIDs = append(allAssetIDs, ids...)
	}

	// 写入章节关联的所有资产 ID
	if err := uc.chapterRepo.UpdateAssetIDs(ctx, chapter.ID, allAssetIDs); err != nil {
		uc.log.Errorf("executeExtractAllAssets UpdateAssetIDs failed: chapterID=%d, err=%v", chapter.ID, err)
	}

	_ = uc.chapterRepo.UpdateExtractStatus(ctx, chapter.ID, ExtractStatusCompleted)
}

// collectExistingAssetNames 收集项目中序号小于当前章节的已有资产名称，用于去重
func (uc *ProjectAssetUsecase) collectExistingAssetNames(ctx context.Context, projectID int64, currentChapterNumber int32, assetType int8) ([]string, error) {
	if currentChapterNumber <= 1 {
		return nil, nil
	}
	return uc.repo.ListNamesBefore(ctx, projectID, currentChapterNumber, assetType)
}

// buildProjectInfo 构建作品信息文本，用于给大模型提供作品背景
func (uc *ProjectAssetUsecase) buildProjectInfo(project *AgentProject) string {
	info := fmt.Sprintf("作品名称：%s", project.Name)
	if project.Description != "" {
		info += fmt.Sprintf("\n作品描述：%s", project.Description)
	}
	return info
}

// GenerateAssetImage 提交资产图片生成任务（异步），返回 taskId
// 重新生成时复用已有资产记录，只更新 reference_prompt、generation_status、task_id
func (uc *ProjectAssetUsecase) GenerateAssetImage(ctx context.Context, assetID int64, userID int64) (*AssetGenerateResult, error) {
	// 查询资产信息并校验归属（必须使用请求 ctx 确保鉴权有效）
	asset, err := uc.checkAssetOwner(ctx, assetID, userID)
	if err != nil {
		return nil, err
	}

	// 如果正在处理中（排队中或生成中）且未超时，拒绝重复提交
	if isAssetProcessing(asset) {
		return nil, kratosErrors.BadRequest("GENERATING", "该资产正在处理中，请勿重复提交")
	}

	submitCtx, submitCancel := newAssetSubmitContext()
	defer submitCancel()

	billingPlan, err := uc.prepareAssetImageBillingPlan(submitCtx, userID, asset.ProjectID, asset.AssetType, asset.Name, asset.Description)
	if err != nil {
		return nil, err
	}

	// 后续 DB 写操作使用独立 context，避免 HTTP 请求超时导致写入失败
	dbCtx := submitCtx

	// 创建 Task 记录
	task := &Task{
		UserID:   userID,
		TaskType: 1, // 图片
		TaskKey:  fmt.Sprintf("asset-%d-%d", assetID, time.Now().UnixMilli()),
		InputParams: map[string]interface{}{
			"asset_id":   assetID,
			"asset_name": asset.Name,
		},
		Quantity:   1,
		MaxRetries: 3,
		Status:     1, // 等待
	}
	task, err = uc.taskRepo.Create(dbCtx, task)
	if err != nil {
		uc.cancelBillingPlan(dbCtx, billingPlan)
		return nil, err
	}
	uc.bindBillingPlanTask(dbCtx, billingPlan, task.ID)

	// 更新 asset: 关联 taskId + 标记排队中 + 清空旧提示词（获取信号量后更新为生成中）
	_ = uc.repo.Update(dbCtx, &ProjectAsset{
		ID:               asset.ID,
		TaskID:           &task.ID,
		GenerationStatus: GenStatusQueued,
		ReferencePrompt:  " ", // 占位触发更新，executeAssetImageGeneration 中会覆盖为真实值
	})

	// 异步执行生成
	go uc.executeAssetImageGeneration(asset, task.ID, userID, billingPlan)

	return &AssetGenerateResult{
		AssetID: asset.ID,
		TaskID:  task.ID,
	}, nil
}

// getProjectStylePrompt 根据项目ID获取项目关联的全局风格提示词
func (uc *ProjectAssetUsecase) getProjectStylePrompt(ctx context.Context, projectID int64, userID int64) string {
	project, err := uc.projectRepo.FindByID(ctx, projectID)
	if err != nil || project.StyleID == nil || *project.StyleID == 0 {
		return ""
	}
	style, err := uc.styleRepo.FindVisibleByID(ctx, userID, *project.StyleID)
	if err != nil || style.StylePrompt == "" {
		return ""
	}
	return style.StylePrompt
}

// executeAssetImageGeneration 执行单个资产的图片生成全流程（在 goroutine 中调用）
func (uc *ProjectAssetUsecase) executeAssetImageGeneration(asset *ProjectAsset, taskID int64, userID int64, billingPlan *assetBillingPlan) {
	uc.executeAssetImageGenerationWithRef(asset, taskID, userID, "", billingPlan)
}

// executeAssetImageGenerationWithRef 执行资产图片生成，referenceImageURL 非空时作为参考图传给AI（微调模式）
func (uc *ProjectAssetUsecase) executeAssetImageGenerationWithRef(asset *ProjectAsset, taskID int64, userID int64, referenceImageURL string, billingPlan *assetBillingPlan) {
	defer func() {
		if r := recover(); r != nil {
			uc.log.Errorf("executeAssetImageGenerationWithRef panic recovered: assetID=%d, taskID=%d, err=%v", asset.ID, taskID, r)
			uc.cancelBillingPlan(context.Background(), billingPlan)
			uc.markAssetFailed(context.Background(), asset.ID, taskID, fmt.Sprintf("内部异常: %v", r))
		}
	}()

	// 获取信号量，控制并发数；使用独立上下文避免影响后续业务操作
	acquireCtx, acquireCancel := context.WithTimeout(context.Background(), SemaphoreAcquireTimeout)
	if err := uc.genSem.Acquire(acquireCtx, 1); err != nil {
		acquireCancel()
		uc.log.Errorf("ImageGeneration semaphore acquire timeout: assetID=%d, err=%v", asset.ID, err)
		uc.cancelBillingPlan(context.Background(), billingPlan)
		uc.markAssetFailed(context.Background(), asset.ID, taskID, "排队超时，请稍后重试")
		return
	}
	acquireCancel() // 获取成功后立即释放等待上下文
	defer uc.genSem.Release(1)

	// 获取信号量后，更新状态为"生成中"（从排队中 -> 生成中）
	_ = uc.repo.Update(context.Background(), &ProjectAsset{
		ID:               asset.ID,
		GenerationStatus: GenStatusGenerating,
	})

	ctx := context.Background()

	uc.log.Infof("ImageGeneration: task_id: %d", taskID)

	_ = uc.taskRepo.UpdateStatus(ctx, taskID, 2, "") // 处理中

	// 1. 生成绘画提示词
	prompt, promptUsage, err := uc.dramaAI.GenerateAssetPrompt(ctx, asset.Name, asset.Description, asset.AssetType)
	if err != nil {
		uc.log.Errorf("GenerateAssetPrompt failed: assetID=%d, err=%v", asset.ID, err)
		uc.cancelBillingPlan(ctx, billingPlan)
		uc.markAssetFailed(ctx, asset.ID, taskID, err.Error())
		return
	}
	uc.confirmUsageBillingHold(ctx, userID, taskID, billingPlan.promptHold, promptUsage, billingHoldBaseCost(billingPlan.promptHold))
	billingPlan.promptHold = nil

	// 回写提示词到资产
	_ = uc.repo.Update(ctx, &ProjectAsset{
		ID:              asset.ID,
		ReferencePrompt: prompt,
	})

	// 拼接项目全局风格提示词，确保生成图片风格一致
	if stylePrompt := uc.getProjectStylePrompt(ctx, asset.ProjectID, userID); stylePrompt != "" {
		prompt = prompt + ", " + stylePrompt
	}

	// 记录请求消息（调用大模型前）— 移到响应后合并记录

	// 2. 调用AI绘画接口（微调模式传入当前图片作为参考）
	image, err := uc.dramaAI.GenerateImage(ctx, prompt, referenceImageURL, "16:9")
	if err != nil {
		uc.log.Errorf("GenerateImage failed: assetID=%d, err=%v", asset.ID, err)
		uc.cancelBillingPlan(ctx, billingPlan)
		uc.markAssetFailed(ctx, asset.ID, taskID, err.Error())
		return
	}

	uc.recordImageMessage(ctx, prompt, image)

	// 3. 转存到 OSS
	uploaded, err := uc.transferGeneratedImageToOSS(ctx, image, userID)
	if err != nil {
		uc.log.Errorf("transferImageToOSS failed: assetID=%d, err=%v", asset.ID, err)
		uc.cancelBillingPlan(ctx, billingPlan)
		uc.markAssetFailed(ctx, asset.ID, taskID, "图片转存到OSS失败，请稍后重试")
		return
	}
	uc.confirmImageBillingHold(ctx, userID, taskID, billingPlan.imageHold, image, billingHoldBaseCost(billingPlan.imageHold))
	billingPlan.imageHold = nil
	ossURL := uploaded.URL
	fileID := uploaded.FileID
	_ = uc.repo.Update(ctx, &ProjectAsset{
		ID:              asset.ID,
		ReferenceFileID: &fileID,
	})
	// 生成成功后自动写入用户作品列表
	uc.createAssetUserWork(ctx, userID, uploaded.FileID, image.ModelID, asset.Name, prompt)

	// 4. 标记完成
	_ = uc.repo.Update(ctx, &ProjectAsset{
		ID:               asset.ID,
		ImageURL:         ossURL,
		GenerationStatus: GenStatusCompleted,
	})
	_ = uc.taskRepo.UpdateCompleted(ctx, taskID, decimal.Zero, "")
	var logFileID int64
	if asset.ReferenceFileID != nil {
		logFileID = *asset.ReferenceFileID
	}
	uc.log.Infof("ImageGenerationComplete: task_id: %d, file_id: %d, oss_url: %s", taskID, logFileID, ossURL)
}

// executeAssetImageGenerationWithBilling 执行资产图片生成，在信号量获取后进行预扣（避免排队期间占用余额）
func (uc *ProjectAssetUsecase) executeAssetImageGenerationWithBilling(asset *ProjectAsset, taskID int64, userID int64, referenceImageURL string) {
	defer func() {
		if r := recover(); r != nil {
			uc.log.Errorf("executeAssetImageGenerationWithBilling panic recovered: assetID=%d, taskID=%d, err=%v", asset.ID, taskID, r)
			uc.markAssetFailed(context.Background(), asset.ID, taskID, fmt.Sprintf("内部异常: %v", r))
		}
	}()

	// 1. 先获取信号量，控制并发数
	acquireCtx, acquireCancel := context.WithTimeout(context.Background(), SemaphoreAcquireTimeout)
	if err := uc.genSem.Acquire(acquireCtx, 1); err != nil {
		acquireCancel()
		uc.log.Errorf("ImageGeneration semaphore acquire timeout: assetID=%d, err=%v", asset.ID, err)
		uc.markAssetFailed(context.Background(), asset.ID, taskID, "排队超时，请稍后重试")
		return
	}
	acquireCancel()
	defer uc.genSem.Release(1)

	// 1.1 获取信号量后，更新状态为"生成中"（从排队中 -> 生成中）
	_ = uc.repo.Update(context.Background(), &ProjectAsset{
		ID:               asset.ID,
		GenerationStatus: GenStatusGenerating,
	})

	// 2. 信号量获取后再进行预扣（避免排队期间占用余额）
	submitCtx, submitCancel := newAssetSubmitContext()
	billingPlan, err := uc.prepareAssetImageBillingPlan(submitCtx, userID, asset.ProjectID, asset.AssetType, asset.Name, asset.Description)
	if err != nil {
		submitCancel()
		uc.log.Errorf("ImageGeneration pre-deduct failed: assetID=%d, err=%v", asset.ID, err)
		uc.markAssetFailed(context.Background(), asset.ID, taskID, "余额不足或预扣失败")
		return
	}
	uc.bindBillingPlanTask(submitCtx, billingPlan, taskID)
	submitCancel()

	// 3. 执行生成逻辑（直接调用内部方法，不再获取信号量，避免死锁）
	uc.doExecuteAssetImageGeneration(asset, taskID, userID, referenceImageURL, billingPlan)
}

// doExecuteAssetImageGeneration 执行资产图片生成的核心逻辑（不获取信号量，由调用方控制并发）
func (uc *ProjectAssetUsecase) doExecuteAssetImageGeneration(asset *ProjectAsset, taskID int64, userID int64, referenceImageURL string, billingPlan *assetBillingPlan) {
	defer func() {
		if r := recover(); r != nil {
			uc.log.Errorf("doExecuteAssetImageGeneration panic recovered: assetID=%d, taskID=%d, err=%v", asset.ID, taskID, r)
			uc.cancelBillingPlan(context.Background(), billingPlan)
			uc.markAssetFailed(context.Background(), asset.ID, taskID, fmt.Sprintf("内部异常: %v", r))
		}
	}()

	ctx := context.Background()

	uc.log.Infof("ImageGeneration: task_id: %d", taskID)

	_ = uc.taskRepo.UpdateStatus(ctx, taskID, 2, "") // 处理中

	// 1. 生成绘画提示词
	prompt, promptUsage, err := uc.dramaAI.GenerateAssetPrompt(ctx, asset.Name, asset.Description, asset.AssetType)
	if err != nil {
		uc.log.Errorf("GenerateAssetPrompt failed: assetID=%d, err=%v", asset.ID, err)
		uc.cancelBillingPlan(ctx, billingPlan)
		uc.markAssetFailed(ctx, asset.ID, taskID, err.Error())
		return
	}
	uc.confirmUsageBillingHold(ctx, userID, taskID, billingPlan.promptHold, promptUsage, billingHoldBaseCost(billingPlan.promptHold))
	billingPlan.promptHold = nil

	// 回写提示词到资产
	_ = uc.repo.Update(ctx, &ProjectAsset{
		ID:              asset.ID,
		ReferencePrompt: prompt,
	})

	// 拼接项目全局风格提示词，确保生成图片风格一致
	if stylePrompt := uc.getProjectStylePrompt(ctx, asset.ProjectID, userID); stylePrompt != "" {
		prompt = prompt + ", " + stylePrompt
	}

	// 2. 调用AI绘画接口（微调模式传入当前图片作为参考）
	image, err := uc.dramaAI.GenerateImage(ctx, prompt, referenceImageURL, "16:9")
	if err != nil {
		uc.log.Errorf("GenerateImage failed: assetID=%d, err=%v", asset.ID, err)
		uc.cancelBillingPlan(ctx, billingPlan)
		uc.markAssetFailed(ctx, asset.ID, taskID, err.Error())
		return
	}

	uc.recordImageMessage(ctx, prompt, image)

	// 3. 转存到 OSS
	uploaded, err := uc.transferGeneratedImageToOSS(ctx, image, userID)
	if err != nil {
		uc.log.Errorf("transferImageToOSS failed: assetID=%d, err=%v", asset.ID, err)
		uc.cancelBillingPlan(ctx, billingPlan)
		uc.markAssetFailed(ctx, asset.ID, taskID, "图片转存到OSS失败，请稍后重试")
		return
	}
	uc.confirmImageBillingHold(ctx, userID, taskID, billingPlan.imageHold, image, billingHoldBaseCost(billingPlan.imageHold))
	billingPlan.imageHold = nil
	ossURL := uploaded.URL
	fileID := uploaded.FileID
	_ = uc.repo.Update(ctx, &ProjectAsset{
		ID:              asset.ID,
		ReferenceFileID: &fileID,
	})
	// 生成成功后自动写入用户作品列表
	uc.createAssetUserWork(ctx, userID, uploaded.FileID, image.ModelID, asset.Name, prompt)

	// 4. 标记完成
	_ = uc.repo.Update(ctx, &ProjectAsset{
		ID:               asset.ID,
		ImageURL:         ossURL,
		GenerationStatus: GenStatusCompleted,
	})
	_ = uc.taskRepo.UpdateCompleted(ctx, taskID, decimal.Zero, "")
	var logFileID int64
	if asset.ReferenceFileID != nil {
		logFileID = *asset.ReferenceFileID
	}
	uc.log.Infof("ImageGenerationComplete: task_id: %d, file_id: %d, oss_url: %s", taskID, logFileID, ossURL)
}

// markAssetFailed 标记资产和任务为失败
func (uc *ProjectAssetUsecase) markAssetFailed(ctx context.Context, assetID int64, taskID int64, errMsg string) {
	if len(errMsg) > 1800 {
		errMsg = errMsg[:1800]
	}
	_ = uc.repo.Update(ctx, &ProjectAsset{
		ID:               assetID,
		GenerationStatus: GenStatusFailed,
	})
	_ = uc.taskRepo.UpdateStatus(ctx, taskID, 4, errMsg)
}

// recordImageMessage 记录图片生成的合并消息到 messages 表（包含请求和响应）
func (uc *ProjectAssetUsecase) recordImageMessage(ctx context.Context, prompt string, image *GeneratedImage) {
	now := time.Now()
	finishOk := int8(1)
	modelID := image.ModelID
	channelID := image.ChannelID

	// 构建响应 JSON（不存储 base64 数据）
	responseData := map[string]interface{}{
		"type":             "image_generation",
		"url":              image.URL,
		"mime_type":        image.MimeType,
		"reference_prompt": image.ReferencePrompt,
		"output_tokens":    image.OutputTokens,
		"total_tokens":     image.TotalTokens,
	}
	outputJSON, err := json.Marshal(responseData)
	if err != nil {
		uc.log.Warnf("recordImageMessage: JSON序列化失败: %v", err)
		return
	}
	msg := &Message{
		ConversationID:    0,
		ModelID:           modelID,
		ChannelID:         channelID,
		InputContent:      prompt,
		InputContentType:  1, // 文本
		OutputContent:     string(outputJSON),
		OutputContentType: 2, // 图片
		PromptTokens:      int32(image.TotalTokens - image.OutputTokens),
		CompletionTokens:  int32(image.OutputTokens),
		TotalTokens:       int32(image.TotalTokens),
		Status:            3, // 完成
		FinishReason:      &finishOk,
		FinishedAt:        &now,
	}
	if _, err := uc.msgRepo.Create(ctx, msg); err != nil {
		uc.log.Warnf("recordImageMessage: 创建消息失败: %v", err)
	}
}

// BatchGenerateAssetImages 批量提交资产图片生成任务（异步）
func (uc *ProjectAssetUsecase) BatchGenerateAssetImages(ctx context.Context, projectID int64, chapterID int64, assetType int8, assetIDs []int64, userID int64) (*BatchGenerateResult, error) {
	// 校验使用请求 ctx
	if err := uc.checkProjectOwner(ctx, projectID, userID); err != nil {
		return nil, err
	}
	if chapterID > 0 {
		chapter, err := uc.chapterRepo.FindByID(ctx, chapterID)
		if err != nil {
			return nil, kratosErrors.BadRequest("INVALID_PARAM", "章节不存在")
		}
		if chapter.ProjectID != projectID {
			return nil, kratosErrors.BadRequest("INVALID_PARAM", "章节不属于该项目")
		}
	}

	var assets []*ProjectAsset
	if len(assetIDs) > 0 {
		foundAssets, err := uc.repo.FindByIDs(ctx, assetIDs)
		if err != nil {
			return nil, err
		}

		chapterAssetIDs := map[int64]struct{}{}
		if chapterID > 0 {
			chapterAssets, err := uc.repo.ListAllByChapter(ctx, projectID, chapterID)
			if err != nil {
				return nil, err
			}
			for _, asset := range chapterAssets {
				chapterAssetIDs[asset.ID] = struct{}{}
			}
		}

		assetByID := make(map[int64]*ProjectAsset, len(foundAssets))
		for _, asset := range foundAssets {
			if asset.ProjectID != projectID {
				continue
			}
			if assetType > 0 && asset.AssetType != assetType {
				continue
			}
			if chapterID > 0 {
				if _, ok := chapterAssetIDs[asset.ID]; !ok {
					continue
				}
			}
			assetByID[asset.ID] = asset
		}

		assets = make([]*ProjectAsset, 0, len(assetIDs))
		for _, assetID := range assetIDs {
			if asset, ok := assetByID[assetID]; ok {
				assets = append(assets, asset)
			}
		}
	} else {
		var err error
		assets, _, err = uc.repo.List(ctx, projectID, assetType, chapterID, 1, 1000)
		if err != nil {
			return nil, err
		}
	}
	if len(assets) == 0 {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "未找到符合条件的资产")
	}

	results := make([]*AssetGenerateResult, 0, len(assets))
	var skipped []*SkippedAsset

	for _, asset := range assets {
		// 跳过正在处理中（排队中或生成中）且未超时的资产
		if isAssetProcessing(asset) {
			uc.log.Infof("BatchGenerate skip processing asset: assetID=%d, status=%d", asset.ID, asset.GenerationStatus)
			skipped = append(skipped, &SkippedAsset{
				AssetID: asset.ID,
				Name:    asset.Name,
				Reason:  "generating",
			})
			continue
		}

		submitCtx, submitCancel := newAssetSubmitContext()

		task := &Task{
			UserID:   userID,
			TaskType: 1,
			TaskKey:  fmt.Sprintf("asset-%d-%d", asset.ID, time.Now().UnixMilli()),
			InputParams: map[string]any{
				"asset_id":   asset.ID,
				"asset_name": asset.Name,
			},
			Quantity:   1,
			MaxRetries: 3,
			Status:     1,
		}
		createdTask, err := uc.taskRepo.Create(submitCtx, task)
		if err != nil {
			uc.log.Errorf("BatchGenerate create task failed: assetID=%d, err=%v", asset.ID, err)
			submitCancel()
			return nil, err
		}
		task = createdTask

		// 初始状态设为"排队中"，获取信号量后再更新为"生成中"
		// 同时清除已有图片（ReferenceFileID），生成成功后会填充新的值
		clearFileID := int64(0)
		_ = uc.repo.Update(submitCtx, &ProjectAsset{
			ID:               asset.ID,
			TaskID:           &task.ID,
			GenerationStatus: GenStatusQueued,
			ReferencePrompt:  " ",
			ReferenceFileID:  &clearFileID,
		})
		submitCancel()

		// 异步执行生成（预扣在信号量获取后进行，避免排队期间占用余额）
		go uc.executeAssetImageGenerationWithBilling(asset, task.ID, userID, "")

		results = append(results, &AssetGenerateResult{
			AssetID: asset.ID,
			TaskID:  task.ID,
			Name:    asset.Name,
		})
	}

	return &BatchGenerateResult{
		Success: results,
		Skipped: skipped,
	}, nil
}

// AIGenerateAsset 用户手动创建资产，异步执行AI描述丰富化、绘画提示词生成、图片生成全流程
func (uc *ProjectAssetUsecase) AIGenerateAsset(ctx context.Context, asset *ProjectAsset, userID int64) (*AssetGenerateResult, error) {
	if err := uc.checkProjectOwner(ctx, asset.ProjectID, userID); err != nil {
		return nil, err
	}
	// 校验章节
	if asset.ChapterID != nil && *asset.ChapterID > 0 {
		chapter, err := uc.chapterRepo.FindByID(ctx, *asset.ChapterID)
		if err != nil {
			return nil, kratosErrors.BadRequest("INVALID_PARAM", "章节不存在")
		}
		if chapter.ProjectID != asset.ProjectID {
			return nil, kratosErrors.BadRequest("INVALID_PARAM", "章节不属于该项目")
		}
	}

	// 后续写操作使用独立 context，避免 HTTP 请求超时导致写入失败
	submitCtx, submitCancel := newAssetSubmitContext()
	defer submitCancel()

	dbCtx := submitCtx
	hasReferenceImage := asset.ReferenceFileID != nil && *asset.ReferenceFileID > 0
	billingPlan, err := uc.prepareAIGenerateBillingPlan(dbCtx, userID, asset.ProjectID, asset.AssetType, asset.Name, asset.Description, hasReferenceImage)
	if err != nil {
		return nil, err
	}

	// 1. 在事务内创建资产和任务记录，确保原子性（避免孤立记录）
	asset.Status = 1
	asset.GenerationStatus = GenStatusQueued
	var created *ProjectAsset
	var task *Task
	if err := uc.billingUc.tm.InTx(dbCtx, func(txCtx context.Context) error {
		var createErr error
		created, createErr = uc.repo.Create(txCtx, asset)
		if createErr != nil {
			return createErr
		}
		task = &Task{
			UserID:   userID,
			TaskType: 1,
			TaskKey:  fmt.Sprintf("asset-ai-%d-%d", created.ID, time.Now().UnixMilli()),
			InputParams: map[string]interface{}{
				"asset_id":   created.ID,
				"asset_name": asset.Name,
				"mode":       "ai_generate",
			},
			Quantity:   1,
			MaxRetries: 3,
			Status:     1,
		}
		task, createErr = uc.taskRepo.Create(txCtx, task)
		if createErr != nil {
			return createErr
		}
		// 关联 taskId
		return uc.repo.Update(txCtx, &ProjectAsset{
			ID:     created.ID,
			TaskID: &task.ID,
		})
	}); err != nil {
		uc.cancelBillingPlan(dbCtx, billingPlan)
		return nil, err
	}
	uc.bindBillingPlanTask(dbCtx, billingPlan, task.ID)

	// 3. 异步执行全流程
	go uc.executeAIGenerateAsset(created, asset.Name, asset.Description, asset.AssetType, hasReferenceImage, task.ID, userID, billingPlan)

	return &AssetGenerateResult{
		AssetID: created.ID,
		TaskID:  task.ID,
	}, nil
}

// executeAIGenerateAsset 异步执行 AI 资产生成全流程
// 有参考图：仅生成描述 → 完成
// 无参考图有描述：丰富描述 → 生成提示词 → 生成图片
// 无参考图无描述：根据名称生成描述 → 生成提示词 → 生成图片
func (uc *ProjectAssetUsecase) executeAIGenerateAsset(asset *ProjectAsset, name, description string, assetType int8, hasReferenceImage bool, taskID int64, userID int64, billingPlan *assetBillingPlan) {
	defer func() {
		if r := recover(); r != nil {
			uc.log.Errorf("executeAIGenerateAsset panic recovered: assetID=%d, taskID=%d, err=%v", asset.ID, taskID, r)
			uc.cancelBillingPlan(context.Background(), billingPlan)
			uc.markAssetFailed(context.Background(), asset.ID, taskID, fmt.Sprintf("内部异常: %v", r))
		}
	}()

	// 获取信号量，控制并发数；使用独立上下文避免影响后续业务操作
	acquireCtx, acquireCancel := context.WithTimeout(context.Background(), SemaphoreAcquireTimeout)
	if err := uc.genSem.Acquire(acquireCtx, 1); err != nil {
		acquireCancel()
		uc.log.Errorf("AIGenerateAsset semaphore acquire timeout: assetID=%d, err=%v", asset.ID, err)
		uc.cancelBillingPlan(context.Background(), billingPlan)
		uc.markAssetFailed(context.Background(), asset.ID, taskID, "排队超时，请稍后重试")
		return
	}
	acquireCancel() // 获取成功后立即释放等待上下文
	defer uc.genSem.Release(1)

	// 获取信号量后，更新状态为"生成中"（从排队中 -> 生成中）
	_ = uc.repo.Update(context.Background(), &ProjectAsset{
		ID:               asset.ID,
		GenerationStatus: GenStatusGenerating,
	})

	ctx := context.Background()

	_ = uc.taskRepo.UpdateStatus(ctx, taskID, 2, "") // 处理中

	// 1. 丰富化描述
	userInput := fmt.Sprintf("名称：%s\n描述：%s", name, description)
	extracted, extractUsage, err := uc.dramaAI.ExtractAssets(ctx, userInput, assetType, "", nil)
	if err != nil {
		uc.log.Errorf("AIGenerateAsset ExtractAssets failed: %v", err)
		uc.cancelBillingPlan(ctx, billingPlan)
		uc.markAssetFailed(ctx, asset.ID, taskID, err.Error())
		return
	}
	uc.confirmUsageBillingHold(ctx, userID, taskID, billingPlan.extractHold, extractUsage, billingHoldBaseCost(billingPlan.extractHold))
	billingPlan.extractHold = nil

	enrichedDesc := description
	if len(extracted) > 0 && extracted[0].Description != "" {
		enrichedDesc = extracted[0].Description
	}

	// 回写丰富化后的描述
	_ = uc.repo.Update(ctx, &ProjectAsset{
		ID:          asset.ID,
		Description: enrichedDesc,
	})

	// 有参考图时仅生成描述，不生成提示词和图片
	if hasReferenceImage {
		_ = uc.repo.Update(ctx, &ProjectAsset{
			ID:               asset.ID,
			GenerationStatus: GenStatusCompleted,
		})
		_ = uc.taskRepo.UpdateCompleted(ctx, taskID, decimal.Zero, "")
		return
	}

	// 2. 生成AI绘画提示词
	prompt, promptUsage, err := uc.dramaAI.GenerateAssetPrompt(ctx, name, enrichedDesc, assetType)
	if err != nil {
		uc.log.Errorf("AIGenerateAsset GenerateAssetPrompt failed: %v", err)
		uc.cancelBillingPlan(ctx, billingPlan)
		uc.markAssetFailed(ctx, asset.ID, taskID, err.Error())
		return
	}
	uc.confirmUsageBillingHold(ctx, userID, taskID, billingPlan.promptHold, promptUsage, billingHoldBaseCost(billingPlan.promptHold))
	billingPlan.promptHold = nil

	_ = uc.repo.Update(ctx, &ProjectAsset{
		ID:              asset.ID,
		ReferencePrompt: prompt,
	})

	// 拼接项目全局风格提示词，确保生成图片风格一致
	if stylePrompt := uc.getProjectStylePrompt(ctx, asset.ProjectID, userID); stylePrompt != "" {
		prompt = prompt + ", " + stylePrompt
	}

	// 记录请求消息（调用大模型前）— 移到响应后合并记录

	// 3. 生成图片
	image, err := uc.dramaAI.GenerateImage(ctx, prompt, "", "16:9")
	if err != nil {
		uc.log.Errorf("AIGenerateAsset GenerateImage failed: %v", err)
		uc.cancelBillingPlan(ctx, billingPlan)
		uc.markAssetFailed(ctx, asset.ID, taskID, err.Error())
		return
	}

	uc.recordImageMessage(ctx, prompt, image)

	// 4. 转存到 OSS
	uploaded, err := uc.transferGeneratedImageToOSS(ctx, image, userID)
	if err != nil {
		uc.log.Errorf("AIGenerateAsset transferOSS failed: %v", err)
		uc.cancelBillingPlan(ctx, billingPlan)
		uc.markAssetFailed(ctx, asset.ID, taskID, "图片转存到OSS失败，请稍后重试")
		return
	}
	uc.confirmImageBillingHold(ctx, userID, taskID, billingPlan.imageHold, image, billingHoldBaseCost(billingPlan.imageHold))
	billingPlan.imageHold = nil
	ossURL := uploaded.URL
	fileID := uploaded.FileID
	_ = uc.repo.Update(ctx, &ProjectAsset{
		ID:              asset.ID,
		ReferenceFileID: &fileID,
	})
	// 生成成功后自动写入用户作品列表
	uc.createAssetUserWork(ctx, userID, uploaded.FileID, image.ModelID, name, prompt)

	// 5. 标记完成
	_ = uc.repo.Update(ctx, &ProjectAsset{
		ID:               asset.ID,
		ImageURL:         ossURL,
		GenerationStatus: GenStatusCompleted,
	})
	_ = uc.taskRepo.UpdateCompleted(ctx, taskID, decimal.Zero, "")
}

// createAssetUserWork 生成成功后写入用户作品列表
func (uc *ProjectAssetUsecase) createAssetUserWork(ctx context.Context, userID int64, fileID int64, modelID int64, title string, prompt string) {
	fileIDPtr := fileID
	modelID32 := int32(modelID)
	work := &UserWork{
		UserID:   userID,
		ModelID:  &modelID32,
		Title:    title,
		WorkType: 1, // 图片
		FileID:   &fileIDPtr,
		Prompt:   prompt,
		Status:   1, // 正常
	}
	if _, err := uc.userWorkRepo.Create(ctx, work); err != nil {
		uc.log.Warnf("createAssetUserWork failed: userID=%d, err=%v", userID, err)
	}
}
