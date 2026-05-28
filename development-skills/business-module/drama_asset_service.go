package service

import (
	"context"

	pb "github.com/go-kratos/kratos-layout/api/drama/v1"
	"github.com/go-kratos/kratos-layout/internal/biz"
	"github.com/go-kratos/kratos-layout/internal/pkg"
	kratosErrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/log"
)

type DramaAssetService struct {
	pb.UnimplementedDramaAssetServer
	uc  *biz.ProjectAssetUsecase
	log *log.Helper
}

func NewDramaAssetService(uc *biz.ProjectAssetUsecase, logger log.Logger) *DramaAssetService {
	return &DramaAssetService{uc: uc, log: log.NewHelper(logger)}
}

func (s *DramaAssetService) CreateDramaAsset(ctx context.Context, req *pb.CreateDramaAssetRequest) (*pb.CreateDramaAssetReply, error) {
	if req.ProjectId == 0 {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "project_id不能为空")
	}
	if req.Name == "" {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "name不能为空")
	}
	if req.AssetType < 1 || req.AssetType > 3 {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "asset_type无效")
	}

	asset := &biz.ProjectAsset{
		ProjectID:       req.ProjectId,
		AssetType:       int8(req.AssetType),
		Name:            req.Name,
		Description:     req.Description,
		ReferencePrompt: req.ReferencePrompt,
		SortOrder:       req.SortOrder,
	}
	if req.ChapterId > 0 {
		asset.ChapterID = &req.ChapterId
	}
	if req.ReferenceFileId > 0 {
		asset.ReferenceFileID = &req.ReferenceFileId
	}
	if req.ExtraInfo != nil {
		asset.ExtraInfo = req.ExtraInfo.AsMap()
	}

	userID, _ := pkg.UserIDFromContext(ctx)
	result, err := s.uc.CreateAsset(ctx, asset, userID)
	if err != nil {
		s.log.Errorf("CreateDramaAsset failed: %v", err)
		return nil, err
	}

	return &pb.CreateDramaAssetReply{
		Id: result.ID,
	}, nil
}

func (s *DramaAssetService) UpdateDramaAsset(ctx context.Context, req *pb.UpdateDramaAssetRequest) (*pb.UpdateDramaAssetReply, error) {
	if req.Id == 0 {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "id不能为空")
	}
	if req.Mode < 0 || req.Mode > 2 {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "mode无效，必须为0(仅修改描述)、1(重新生成图片)或2(微调)")
	}

	userID, _ := pkg.UserIDFromContext(ctx)
	result, err := s.uc.UpdateAssetWithMode(ctx, req.Id, req.Name, req.Description, int8(req.Mode), userID)
	if err != nil {
		s.log.Errorf("UpdateDramaAsset failed: %v", err)
		return nil, err
	}

	return &pb.UpdateDramaAssetReply{
		TaskId: result.TaskID,
	}, nil
}

func (s *DramaAssetService) DeleteDramaAsset(ctx context.Context, req *pb.DeleteDramaAssetRequest) (*pb.DeleteDramaAssetReply, error) {
	if req.Id == 0 {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "id不能为空")
	}

	userID, _ := pkg.UserIDFromContext(ctx)
	if err := s.uc.DeleteAsset(ctx, req.Id, userID); err != nil {
		s.log.Errorf("DeleteDramaAsset failed: %v", err)
		return nil, err
	}

	return &pb.DeleteDramaAssetReply{}, nil
}

func (s *DramaAssetService) GetDramaAsset(ctx context.Context, req *pb.GetDramaAssetRequest) (*pb.GetDramaAssetReply, error) {
	if req.Id == 0 {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "id不能为空")
	}

	userID, _ := pkg.UserIDFromContext(ctx)
	asset, err := s.uc.GetAsset(ctx, req.Id, userID)
	if err != nil {
		s.log.Errorf("GetDramaAsset failed: %v", err)
		return nil, err
	}

	return &pb.GetDramaAssetReply{
		Data: toBizAssetItem(asset),
	}, nil
}

func (s *DramaAssetService) ListDramaAsset(ctx context.Context, req *pb.ListDramaAssetRequest) (*pb.ListDramaAssetReply, error) {
	if req.ProjectId == 0 {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "project_id不能为空")
	}
	if req.AssetType < 0 || req.AssetType > 3 {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "asset_type无效，必须为0(全部) 1(角色) 2(场景) 3(道具)")
	}

	userID, _ := pkg.UserIDFromContext(ctx)
	list, total, err := s.uc.ListAssets(ctx, req.ProjectId, userID, int8(req.AssetType), req.ChapterId, int(req.Page), int(req.PageSize))
	if err != nil {
		s.log.Errorf("ListDramaAsset failed: %v", err)
		return nil, err
	}

	items := make([]*pb.DramaAssetItem, 0, len(list))
	for _, a := range list {
		items = append(items, toBizAssetItem(a))
	}

	return &pb.ListDramaAssetReply{
		List:     items,
		Total:    total,
		Page:     req.Page,
		PageSize: req.PageSize,
	}, nil
}

func (s *DramaAssetService) ExtractDramaAsset(ctx context.Context, req *pb.ExtractDramaAssetRequest) (*pb.ExtractDramaAssetReply, error) {
	if req.ProjectId == 0 {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "project_id不能为空")
	}
	if req.ChapterId == 0 {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "chapter_id不能为空")
	}

	userID, _ := pkg.UserIDFromContext(ctx)
	result, err := s.uc.ExtractAssets(ctx, req.ProjectId, req.ChapterId, userID)
	if err != nil {
		s.log.Errorf("ExtractDramaAsset failed: %v", err)
		return nil, err
	}

	return &pb.ExtractDramaAssetReply{
		ChapterId:     result.ChapterID,
		ExtractStatus: int32(result.ExtractStatus),
	}, nil
}

func (s *DramaAssetService) GenerateAssetImage(ctx context.Context, req *pb.GenerateAssetImageRequest) (*pb.GenerateAssetImageReply, error) {
	if req.Id == 0 {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "id不能为空")
	}

	userID, _ := pkg.UserIDFromContext(ctx)
	result, err := s.uc.GenerateAssetImage(ctx, req.Id, userID)
	if err != nil {
		s.log.Errorf("GenerateAssetImage failed: %v", err)
		return nil, err
	}

	return &pb.GenerateAssetImageReply{
		TaskId:  result.TaskID,
		AssetId: result.AssetID,
	}, nil
}

func (s *DramaAssetService) BatchGenerateAssetImage(ctx context.Context, req *pb.BatchGenerateAssetImageRequest) (*pb.BatchGenerateAssetImageReply, error) {
	if req.ProjectId == 0 {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "project_id不能为空")
	}
	if req.AssetType < 0 || req.AssetType > 3 {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "asset_type无效，必须为0(全部) 1(角色) 2(场景) 3(道具)")
	}

	userID, _ := pkg.UserIDFromContext(ctx)
	result, err := s.uc.BatchGenerateAssetImages(ctx, req.ProjectId, req.ChapterId, int8(req.AssetType), req.AssetIds, userID)
	if err != nil {
		s.log.Errorf("BatchGenerateAssetImage failed: %v", err)
		return nil, err
	}

	items := make([]*pb.BatchGenerateAssetImageItem, 0, len(result.Success))
	for _, r := range result.Success {
		items = append(items, &pb.BatchGenerateAssetImageItem{
			AssetId: r.AssetID,
			Name:    r.Name,
			TaskId:  r.TaskID,
		})
	}

	skipped := make([]*pb.SkippedAssetItem, 0, len(result.Skipped))
	for _, sk := range result.Skipped {
		skipped = append(skipped, &pb.SkippedAssetItem{
			AssetId: sk.AssetID,
			Name:    sk.Name,
			Reason:  sk.Reason,
		})
	}

	return &pb.BatchGenerateAssetImageReply{
		List:         items,
		Skipped:      skipped,
		SuccessCount: int32(len(items)),
		SkippedCount: int32(len(skipped)),
	}, nil
}

// toBizAssetItem 将业务模型转为 proto 响应
func toBizAssetItem(a *biz.ProjectAsset) *pb.DramaAssetItem {
	item := &pb.DramaAssetItem{
		Id:               a.ID,
		AssetType:        int32(a.AssetType),
		Name:             a.Name,
		Description:      a.Description,
		ImageUrl:         a.ImageURL,
		ThumbnailUrl:     a.ThumbnailURL,
		GenerationStatus: int32(a.GenerationStatus),
	}
	if a.TaskID != nil {
		item.TaskId = *a.TaskID
	}
	return item
}

func (s *DramaAssetService) GenStylePrompt(ctx context.Context, req *pb.GenStylePromptRequest) (*pb.GenStylePromptReply, error) {
	if req.Description == "" {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "description不能为空")
	}

	userID, _ := pkg.UserIDFromContext(ctx)
	stylePrompt, err := s.uc.OptimizePrompt(ctx, req.Description, req.ReferenceImageUrl, userID)
	if err != nil {
		s.log.Errorf("GenStylePrompt failed: %v", err)
		return nil, err
	}

	return &pb.GenStylePromptReply{
		StylePrompt: stylePrompt,
	}, nil
}

func (s *DramaAssetService) AIGenerateAsset(ctx context.Context, req *pb.AIGenerateAssetRequest) (*pb.AIGenerateAssetReply, error) {
	if req.ProjectId == 0 {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "project_id不能为空")
	}
	if req.Name == "" {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "name不能为空")
	}
	if req.AssetType < 1 || req.AssetType > 3 {
		return nil, kratosErrors.BadRequest("INVALID_PARAM", "asset_type无效，必须为1(角色)、2(场景)或3(道具)")
	}

	asset := &biz.ProjectAsset{
		ProjectID:   req.ProjectId,
		AssetType:   int8(req.AssetType),
		Name:        req.Name,
		Description: req.Description,
	}
	if req.ChapterId > 0 {
		asset.ChapterID = &req.ChapterId
	}
	if req.ReferenceFileId > 0 {
		asset.ReferenceFileID = &req.ReferenceFileId
	}

	userID, _ := pkg.UserIDFromContext(ctx)
	result, err := s.uc.AIGenerateAsset(ctx, asset, userID)
	if err != nil {
		s.log.Errorf("AIGenerateAsset failed: %v", err)
		return nil, err
	}

	return &pb.AIGenerateAssetReply{
		Id:     result.AssetID,
		TaskId: result.TaskID,
	}, nil
}
