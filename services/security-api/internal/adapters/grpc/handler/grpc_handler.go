package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/services"
	pb "github.com/tantiliumlabs/cloudrunner/services/security-api/proto"
)

type GRPCSecurityServer struct {
	pb.UnimplementedSecurityServiceServer
	service *services.SecurityService
}

func RegisterSecurityService(grpcServer *grpc.Server, service *services.SecurityService) {
	pb.RegisterSecurityServiceServer(grpcServer, &GRPCSecurityServer{service: service})
}

func (s *GRPCSecurityServer) GetLatestPosture(ctx context.Context, req *pb.PostureRequest) (*pb.PayloadResponse, error) {
	clusterID := strings.TrimSpace(req.GetClusterId())
	if clusterID == "" {
		return nil, status.Error(codes.InvalidArgument, "cluster_id is required")
	}

	report, err := s.service.GetLatest(ctx, clusterID)
	if err != nil {
		return nil, status.Errorf(codes.NotFound, "posture report not found: %v", err)
	}

	payload, err := json.Marshal(report)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to encode report: %v", err)
	}

	return &pb.PayloadResponse{ClusterId: clusterID, Payload: payload}, nil
}

func (s *GRPCSecurityServer) GetHistoricalPosture(ctx context.Context, req *pb.HistoryRequest) (*pb.HistoricalResponse, error) {
	clusterID := strings.TrimSpace(req.GetClusterId())
	if clusterID == "" {
		return nil, status.Error(codes.InvalidArgument, "cluster_id is required")
	}

	start, end, err := parseWindow("", req.GetStartTime(), req.GetEndTime())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid time range: %v", err)
	}

	limit := int(req.GetLimit())
	reports, err := s.service.GetHistorical(ctx, clusterID, start, end, limit)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to fetch history: %v", err)
	}

	payloads := make([][]byte, 0, len(reports))
	for _, report := range reports {
		payload, err := json.Marshal(report)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "failed to encode report: %v", err)
		}
		payloads = append(payloads, payload)
	}

	return &pb.HistoricalResponse{ClusterId: clusterID, Payloads: payloads}, nil
}

func (s *GRPCSecurityServer) GetTrend(ctx context.Context, req *pb.TrendRequest) (*pb.TrendResponse, error) {
	clusterID := strings.TrimSpace(req.GetClusterId())
	if clusterID == "" {
		return nil, status.Error(codes.InvalidArgument, "cluster_id is required")
	}

	start, end, err := parseWindow(req.GetWindow(), req.GetStartTime(), req.GetEndTime())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid window: %v", err)
	}

	points, err := s.service.GetTrend(ctx, clusterID, start, end)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to fetch trend: %v", err)
	}

	responsePoints := make([]*pb.TrendPoint, 0, len(points))
	for _, point := range points {
		responsePoints = append(responsePoints, &pb.TrendPoint{
			Timestamp: point.Timestamp.UTC().Format(time.RFC3339),
			Score:     point.Score,
		})
	}

	window := req.GetWindow()
	if window == "" {
		window = "30d"
	}

	return &pb.TrendResponse{ClusterId: clusterID, Window: window, Points: responsePoints}, nil
}

func (s *GRPCSecurityServer) GetSummary(ctx context.Context, req *pb.PostureRequest) (*pb.PayloadResponse, error) {
	clusterID := strings.TrimSpace(req.GetClusterId())
	if clusterID == "" {
		return nil, status.Error(codes.InvalidArgument, "cluster_id is required")
	}

	summary, err := s.service.GetSummary(ctx, clusterID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to fetch summary: %v", err)
	}

	payload, err := json.Marshal(summary)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to encode summary: %v", err)
	}

	return &pb.PayloadResponse{ClusterId: clusterID, Payload: payload}, nil
}

func (s *GRPCSecurityServer) GetVulnerabilityAnalytics(ctx context.Context, req *pb.PostureRequest) (*pb.PayloadResponse, error) {
	return s.analyticsPayload(ctx, req, func(ctx context.Context, clusterID string) (interface{}, error) {
		return s.service.GetVulnerabilityAnalytics(ctx, clusterID)
	})
}

func (s *GRPCSecurityServer) GetComplianceAnalytics(ctx context.Context, req *pb.PostureRequest) (*pb.PayloadResponse, error) {
	return s.analyticsPayload(ctx, req, func(ctx context.Context, clusterID string) (interface{}, error) {
		return s.service.GetComplianceAnalytics(ctx, clusterID)
	})
}

func (s *GRPCSecurityServer) GetRBACAnalytics(ctx context.Context, req *pb.PostureRequest) (*pb.PayloadResponse, error) {
	return s.analyticsPayload(ctx, req, func(ctx context.Context, clusterID string) (interface{}, error) {
		return s.service.GetRBACAnalytics(ctx, clusterID)
	})
}

func (s *GRPCSecurityServer) GetRecommendations(ctx context.Context, req *pb.PostureRequest) (*pb.PayloadResponse, error) {
	return s.analyticsPayload(ctx, req, func(ctx context.Context, clusterID string) (interface{}, error) {
		return s.service.GetRecommendations(ctx, clusterID)
	})
}

func (s *GRPCSecurityServer) GetRiskPriorities(ctx context.Context, req *pb.PostureRequest) (*pb.PayloadResponse, error) {
	return s.analyticsPayload(ctx, req, func(ctx context.Context, clusterID string) (interface{}, error) {
		return s.service.CalculateRiskPriorities(ctx, clusterID)
	})
}

func (s *GRPCSecurityServer) analyticsPayload(ctx context.Context, req *pb.PostureRequest, fetch func(context.Context, string) (interface{}, error)) (*pb.PayloadResponse, error) {
	clusterID := strings.TrimSpace(req.GetClusterId())
	if clusterID == "" {
		return nil, status.Error(codes.InvalidArgument, "cluster_id is required")
	}

	payloadData, err := fetch(ctx, clusterID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to fetch analytics: %v", err)
	}

	payload, err := json.Marshal(payloadData)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to encode analytics: %v", err)
	}

	return &pb.PayloadResponse{ClusterId: clusterID, Payload: payload}, nil
}

func parseWindow(window, startTime, endTime string) (time.Time, time.Time, error) {
	end := time.Now().UTC()
	if strings.TrimSpace(endTime) != "" {
		parsedEnd, err := time.Parse(time.RFC3339, endTime)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		end = parsedEnd.UTC()
	}

	if strings.TrimSpace(startTime) != "" {
		parsedStart, err := time.Parse(time.RFC3339, startTime)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		start := parsedStart.UTC()
		if start.After(end) {
			return time.Time{}, time.Time{}, fmt.Errorf("start_time after end_time")
		}
		return start, end, nil
	}

	if window == "" {
		window = "30d"
	}

	if strings.HasSuffix(window, "d") {
		days, err := time.ParseDuration(strings.TrimSuffix(window, "d") + "24h")
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		return end.Add(-days), end, nil
	}

	duration, err := time.ParseDuration(window)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	return end.Add(-duration), end, nil
}
