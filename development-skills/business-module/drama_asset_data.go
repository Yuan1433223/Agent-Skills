package data

import (
	"context"
	"time"

	"github.com/go-kratos/kratos-layout/internal/biz"
	"github.com/go-kratos/kratos-layout/internal/data/models"

	"github.com/go-kratos/kratos/v2/log"
)

// projectAssetRepo 仓储实现
type projectAssetRepo struct {
	data   *Data
	signer *URLSigner
	log    *log.Helper
}

func NewProjectAssetRepo(data *Data, signer *URLSigner, logger log.Logger) biz.ProjectAssetRepo {
	return &projectAssetRepo{data: data, signer: signer, log: log.NewHelper(logger)}
}

func (r *projectAssetRepo) Create(ctx context.Context, asset *biz.ProjectAsset) (*biz.ProjectAsset, error) {
	rec := toProjectAssetRecord(asset)
	if err := r.data.db.WithContext(ctx).Create(rec).Error; err != nil {
		return nil, err
	}
	return toBizProjectAsset(rec), nil
}

func (r *projectAssetRepo) BatchCreate(ctx context.Context, assets []*biz.ProjectAsset) ([]*biz.ProjectAsset, error) {
	records := make([]*models.ProjectAssetRecord, 0, len(assets))
	for _, a := range assets {
		records = append(records, toProjectAssetRecord(a))
	}
	if err := r.data.db.WithContext(ctx).Create(&records).Error; err != nil {
		return nil, err
	}
	result := make([]*biz.ProjectAsset, 0, len(records))
	for _, rec := range records {
		result = append(result, toBizProjectAsset(rec))
	}
	return result, nil
}

func (r *projectAssetRepo) Update(ctx context.Context, asset *biz.ProjectAsset) error {
	updates := map[string]interface{}{}
	if asset.ChapterID != nil {
		updates["chapter_id"] = asset.ChapterID
	}
	if asset.Name != "" {
		updates["name"] = asset.Name
	}
	if asset.Description != "" {
		updates["description"] = asset.Description
	}
	if asset.ReferencePrompt != "" {
		updates["reference_prompt"] = asset.ReferencePrompt
	}
	if asset.ReferenceFileID != nil {
		updates["reference_file_id"] = asset.ReferenceFileID
	}
	if asset.ExtraInfo != nil {
		updates["extra_info"] = models.InputParamsJSON(asset.ExtraInfo)
	}
	if asset.SortOrder > 0 {
		updates["sort_order"] = asset.SortOrder
	}
	if asset.GenerationStatus > 0 {
		updates["generation_status"] = asset.GenerationStatus
	}
	if asset.TaskID != nil {
		updates["task_id"] = asset.TaskID
	}
	return r.data.db.WithContext(ctx).Model(&models.ProjectAssetRecord{}).
		Where("id = ? AND deleted_at IS NULL", asset.ID).
		Updates(updates).Error
}

func (r *projectAssetRepo) Delete(ctx context.Context, id int64) error {
	now := time.Now()
	return r.data.db.WithContext(ctx).Model(&models.ProjectAssetRecord{}).
		Where("id = ? AND deleted_at IS NULL", id).
		Update("deleted_at", now).Error
}

func (r *projectAssetRepo) DeleteByProject(ctx context.Context, projectID int64) error {
	now := time.Now()
	return r.data.db.WithContext(ctx).Model(&models.ProjectAssetRecord{}).
		Where("project_id = ? AND deleted_at IS NULL", projectID).
		Update("deleted_at", now).Error
}

func (r *projectAssetRepo) DeleteByChapterAndType(ctx context.Context, projectID int64, chapterID int64, assetType int8) error {
	now := time.Now()
	tx := r.data.db.WithContext(ctx).Model(&models.ProjectAssetRecord{}).
		Where("project_id = ? AND chapter_id = ? AND deleted_at IS NULL", projectID, chapterID)
	if assetType >= 1 && assetType <= 3 {
		tx = tx.Where("asset_type = ?", assetType)
	}
	return tx.Update("deleted_at", now).Error
}

func (r *projectAssetRepo) UnlinkChapter(ctx context.Context, chapterID int64) error {
	return r.data.db.WithContext(ctx).Model(&models.ProjectAssetRecord{}).
		Where("chapter_id = ? AND deleted_at IS NULL", chapterID).
		Update("chapter_id", nil).Error
}

func (r *projectAssetRepo) FindByID(ctx context.Context, id int64) (*biz.ProjectAsset, error) {
	var rec models.ProjectAssetRecord
	if err := r.data.db.WithContext(ctx).
		Where("deleted_at IS NULL").First(&rec, id).Error; err != nil {
		return nil, err
	}
	asset := toBizProjectAsset(&rec)
	if err := r.fillImageURL(ctx, asset); err != nil {
		return nil, err
	}
	return asset, nil
}

func (r *projectAssetRepo) FindByIDs(ctx context.Context, ids []int64) ([]*biz.ProjectAsset, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var records []models.ProjectAssetRecord
	if err := r.data.db.WithContext(ctx).
		Where("id IN ? AND deleted_at IS NULL", ids).
		Find(&records).Error; err != nil {
		return nil, err
	}
	list := make([]*biz.ProjectAsset, 0, len(records))
	for i := range records {
		list = append(list, toBizProjectAsset(&records[i]))
	}
	if err := r.fillImageURLs(ctx, list); err != nil {
		return nil, err
	}
	return list, nil
}

func (r *projectAssetRepo) List(ctx context.Context, projectID int64, assetType int8, chapterID int64, page, pageSize int) ([]*biz.ProjectAsset, int32, error) {
	var records []models.ProjectAssetRecord
	var total int64

	db := r.data.db.WithContext(ctx).Where("project_id = ? AND status = 1 AND deleted_at IS NULL", projectID)
	if assetType > 0 {
		db = db.Where("asset_type = ?", assetType)
	}
	if chapterID > 0 {
		// 按章节过滤时，通过章节记录中的 asset_ids 来匹配资产，
		// 而非直接过滤 chapter_id 字段。
		// 原因：不同章节可能引用同一资产（如跨章节出现的角色），
		// 该资产的 chapter_id 仍指向它被创建时的章节，
		// 但其 ID 已记录在当前章节的 asset_ids 中。
		var chapterRec models.ProjectChapterRecord
		if err := r.data.db.WithContext(ctx).
			Select("asset_ids").
			Where("id = ? AND deleted_at IS NULL", chapterID).
			First(&chapterRec).Error; err != nil {
			return nil, 0, err
		}
		if len(chapterRec.AssetIDs) == 0 {
			return []*biz.ProjectAsset{}, 0, nil
		}
		db = db.Where("id IN ?", []int64(chapterRec.AssetIDs))
	}

	if err := db.Model(&models.ProjectAssetRecord{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	if err := db.Order("sort_order ASC, id DESC").
		Offset((page - 1) * pageSize).Limit(pageSize).
		Find(&records).Error; err != nil {
		return nil, 0, err
	}

	list := make([]*biz.ProjectAsset, 0, len(records))
	for _, rec := range records {
		list = append(list, toBizProjectAsset(&rec))
	}
	if err := r.fillImageURLs(ctx, list); err != nil {
		return nil, 0, err
	}
	return list, int32(total), nil
}

// ============ 关联查询 ============

func (r *projectAssetRepo) fillImageURL(ctx context.Context, asset *biz.ProjectAsset) error {
	if asset.ReferenceFileID == nil || *asset.ReferenceFileID == 0 {
		return nil
	}
	var file models.FileRecord
	if err := r.data.db.WithContext(ctx).Select("file_path").First(&file, *asset.ReferenceFileID).Error; err != nil {
		return nil // 文件不存在时忽略错误
	}
	if file.FilePath == "" {
		return nil
	}
	signedURL, err := r.signer.SignURL(ctx, file.FilePath)
	if err != nil {
		return err
	}
	asset.ImageURL = signedURL
	thumbnailURL, err := r.signer.SignImageURL(ctx, file.FilePath)
	if err != nil {
		return err
	}
	asset.ThumbnailURL = thumbnailURL
	return nil
}

func (r *projectAssetRepo) fillImageURLs(ctx context.Context, assets []*biz.ProjectAsset) error {
	// 收集所有 reference_file_id
	fileIDs := make([]int64, 0)
	for _, a := range assets {
		if a.ReferenceFileID != nil && *a.ReferenceFileID > 0 {
			fileIDs = append(fileIDs, *a.ReferenceFileID)
		}
	}
	if len(fileIDs) == 0 {
		return nil
	}

	// 批量查询
	var files []models.FileRecord
	r.data.db.WithContext(ctx).Select("id, file_path").Where("id IN ?", fileIDs).Find(&files)

	// 构建 fileID -> filePath 映射
	filePathMap := make(map[int64]string, len(files))
	for _, f := range files {
		filePathMap[f.ID] = f.FilePath
	}

	// 批量签名
	signedURLs, err := r.signer.SignFileURLs(ctx, filePathMap)
	if err != nil {
		return err
	}

	// 批量签名缩略图（带图片处理参数）
	thumbnailURLs := make(map[int64]string, len(filePathMap))
	for fileID, objectKey := range filePathMap {
		if objectKey == "" {
			continue
		}
		thumbURL, err := r.signer.SignImageURL(ctx, objectKey)
		if err != nil {
			return err
		}
		thumbnailURLs[fileID] = thumbURL
	}

	// 回填
	for _, a := range assets {
		if a.ReferenceFileID != nil {
			a.ImageURL = signedURLs[*a.ReferenceFileID]
			a.ThumbnailURL = thumbnailURLs[*a.ReferenceFileID]
		}
	}
	return nil
}

// ============ 模型转换 ============

func toBizProjectAsset(m *models.ProjectAssetRecord) *biz.ProjectAsset {
	desc := ""
	if m.Description != nil {
		desc = *m.Description
	}
	prompt := ""
	if m.ReferencePrompt != nil {
		prompt = *m.ReferencePrompt
	}
	return &biz.ProjectAsset{
		ID:               m.ID,
		ProjectID:        m.ProjectID,
		ChapterID:        m.ChapterID,
		AssetType:        m.AssetType,
		Name:             m.Name,
		Description:      desc,
		ReferenceFileID:  m.ReferenceFileID,
		ReferencePrompt:  prompt,
		ExtraInfo:        map[string]interface{}(m.ExtraInfo),
		GenerationStatus: m.GenerationStatus,
		TaskID:           m.TaskID,
		SortOrder:        m.SortOrder,
		Status:           m.Status,
		CreatedAt:        m.CreatedAt,
		UpdatedAt:        m.UpdatedAt,
	}
}

func toProjectAssetRecord(a *biz.ProjectAsset) *models.ProjectAssetRecord {
	var desc *string
	if a.Description != "" {
		desc = &a.Description
	}
	var prompt *string
	if a.ReferencePrompt != "" {
		prompt = &a.ReferencePrompt
	}
	return &models.ProjectAssetRecord{
		BaseModel:        models.BaseModel{ID: a.ID},
		ProjectID:        a.ProjectID,
		ChapterID:        a.ChapterID,
		AssetType:        a.AssetType,
		Name:             a.Name,
		Description:      desc,
		ReferenceFileID:  a.ReferenceFileID,
		ReferencePrompt:  prompt,
		ExtraInfo:        models.InputParamsJSON(a.ExtraInfo),
		GenerationStatus: a.GenerationStatus,
		TaskID:           a.TaskID,
		SortOrder:        a.SortOrder,
		Status:           a.Status,
	}
}

func (r *projectAssetRepo) ListAll(ctx context.Context, projectID int64) ([]*biz.ProjectAsset, error) {
	var records []models.ProjectAssetRecord
	if err := r.data.db.WithContext(ctx).
		Where("project_id = ? AND status = 1", projectID).
		Order("sort_order ASC, id DESC").
		Find(&records).Error; err != nil {
		return nil, err
	}
	list := make([]*biz.ProjectAsset, 0, len(records))
	for _, rec := range records {
		list = append(list, toBizProjectAsset(&rec))
	}
	if err := r.fillImageURLs(ctx, list); err != nil {
		return nil, err
	}
	return list, nil
}

func (r *projectAssetRepo) ListAllByChapter(ctx context.Context, projectID int64, chapterID int64) ([]*biz.ProjectAsset, error) {
	// 通过章节记录中的 asset_ids 查询资产，避免因跨章节引用导致资产遗漏
	var chapterRec models.ProjectChapterRecord
	if err := r.data.db.WithContext(ctx).
		Select("asset_ids").
		Where("id = ? AND deleted_at IS NULL", chapterID).
		First(&chapterRec).Error; err != nil {
		return nil, err
	}
	if len(chapterRec.AssetIDs) == 0 {
		return []*biz.ProjectAsset{}, nil
	}
	var records []models.ProjectAssetRecord
	if err := r.data.db.WithContext(ctx).
		Where("project_id = ? AND status = 1 AND id IN ?", projectID, []int64(chapterRec.AssetIDs)).
		Order("sort_order ASC, id DESC").
		Find(&records).Error; err != nil {
		return nil, err
	}
	list := make([]*biz.ProjectAsset, 0, len(records))
	for _, rec := range records {
		list = append(list, toBizProjectAsset(&rec))
	}
	if err := r.fillImageURLs(ctx, list); err != nil {
		return nil, err
	}
	return list, nil
}

func (r *projectAssetRepo) ListNamesBefore(ctx context.Context, projectID int64, chapterNumber int32, assetType int8) ([]string, error) {
	var names []string
	query := r.data.db.WithContext(ctx).
		Table("project_assets AS a").
		Select("a.name").
		Joins("INNER JOIN project_chapters AS c ON a.chapter_id = c.id").
		Where("a.project_id = ? AND a.status = 1 AND c.chapter_number < ?", projectID, chapterNumber)
	if assetType != 0 {
		query = query.Where("a.asset_type = ?", assetType)
	}
	if err := query.Pluck("a.name", &names).Error; err != nil {
		return nil, err
	}
	return names, nil
}

func (r *projectAssetRepo) ListNameAndIDsBefore(ctx context.Context, projectID int64, chapterNumber int32, assetType int8) (map[string]int64, error) {
	type nameID struct {
		Name string
		ID   int64
	}
	var results []nameID
	query := r.data.db.WithContext(ctx).
		Table("project_assets AS a").
		Select("a.name, a.id").
		Joins("INNER JOIN project_chapters AS c ON a.chapter_id = c.id").
		Where("a.project_id = ? AND a.status = 1 AND c.chapter_number < ?", projectID, chapterNumber)
	if assetType != 0 {
		query = query.Where("a.asset_type = ?", assetType)
	}
	if err := query.Find(&results).Error; err != nil {
		return nil, err
	}
	m := make(map[string]int64, len(results))
	for _, r := range results {
		m[r.Name] = r.ID
	}
	return m, nil
}

func (r *projectAssetRepo) CountByChapter(ctx context.Context, chapterID int64) (total int32, generated int32, err error) {
	var totalCount int64
	if err = r.data.db.WithContext(ctx).Model(&models.ProjectAssetRecord{}).
		Where("chapter_id = ? AND deleted_at IS NULL", chapterID).
		Count(&totalCount).Error; err != nil {
		return 0, 0, err
	}
	var generatedCount int64
	if err = r.data.db.WithContext(ctx).Model(&models.ProjectAssetRecord{}).
		Where("chapter_id = ? AND deleted_at IS NULL AND generation_status = ?", chapterID, 3).
		Count(&generatedCount).Error; err != nil {
		return 0, 0, err
	}
	return int32(totalCount), int32(generatedCount), nil
}

func (r *projectAssetRepo) CountByProject(ctx context.Context, projectID int64) (int32, error) {
	var count int64
	if err := r.data.db.WithContext(ctx).Model(&models.ProjectAssetRecord{}).
		Where("project_id = ? AND deleted_at IS NULL", projectID).
		Count(&count).Error; err != nil {
		return 0, err
	}
	return int32(count), nil
}

func (r *projectAssetRepo) FindAllGenerating(ctx context.Context) ([]*biz.ProjectAsset, error) {
	var records []models.ProjectAssetRecord
	if err := r.data.db.WithContext(ctx).
		Where("generation_status IN ? AND deleted_at IS NULL", []int8{2, 5}). // 2=生成中, 5=排队中
		Find(&records).Error; err != nil {
		return nil, err
	}
	list := make([]*biz.ProjectAsset, 0, len(records))
	for _, rec := range records {
		list = append(list, toBizProjectAsset(&rec))
	}
	return list, nil
}
