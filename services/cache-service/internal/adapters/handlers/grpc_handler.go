package handlers

import (
	"context"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/cache-service/internal/core/services"
	cachepb "github.com/tantiliumlabs/cloudrunner/services/cache-service/proto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type GRPCCacheServer struct {
	cachepb.UnimplementedCacheServiceServer

	cacheService *services.CacheService
}

func NewGRPCCacheServer(cacheService *services.CacheService) *GRPCCacheServer {
	return &GRPCCacheServer{cacheService: cacheService}
}

func (server *GRPCCacheServer) Get(ctx context.Context, request *cachepb.GetRequest) (*cachepb.GetResponse, error) {
	if request.GetKey() == "" {
		return nil, status.Error(codes.InvalidArgument, "key is required")
	}

	value, found, err := server.cacheService.Get(ctx, request.GetKey())
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}

	return &cachepb.GetResponse{Value: value, Found: found}, nil
}

func (server *GRPCCacheServer) Set(ctx context.Context, request *cachepb.SetRequest) (*cachepb.SetResponse, error) {
	if request.GetKey() == "" {
		return nil, status.Error(codes.InvalidArgument, "key is required")
	}
	if request.GetValue() == "" {
		return nil, status.Error(codes.InvalidArgument, "value is required")
	}

	itemTTL := time.Duration(request.GetTtlSeconds()) * time.Second
	if err := server.cacheService.Set(ctx, request.GetKey(), request.GetValue(), itemTTL); err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}

	return &cachepb.SetResponse{Success: true}, nil
}

func (server *GRPCCacheServer) Delete(ctx context.Context, request *cachepb.DeleteRequest) (*cachepb.DeleteResponse, error) {
	if request.GetKey() == "" {
		return nil, status.Error(codes.InvalidArgument, "key is required")
	}

	if err := server.cacheService.Delete(ctx, request.GetKey()); err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}

	return &cachepb.DeleteResponse{Success: true}, nil
}

func (server *GRPCCacheServer) Exists(ctx context.Context, request *cachepb.ExistsRequest) (*cachepb.ExistsResponse, error) {
	if request.GetKey() == "" {
		return nil, status.Error(codes.InvalidArgument, "key is required")
	}

	exists, err := server.cacheService.Exists(ctx, request.GetKey())
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}

	return &cachepb.ExistsResponse{Exists: exists}, nil
}
