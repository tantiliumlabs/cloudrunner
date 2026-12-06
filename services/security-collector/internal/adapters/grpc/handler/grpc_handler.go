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

	"github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/core/services"
	pb "github.com/tantiliumlabs/cloudrunner/services/security-collector/proto/security-collector/proto"
)

type GRPCCollectorServer struct {
	pb.UnimplementedCollectorServiceServer
	service *services.CollectorService
}

func RegisterCollectorServer(grpcServer *grpc.Server, service *services.CollectorService) {
	pb.RegisterCollectorServiceServer(grpcServer, &GRPCCollectorServer{service: service})
}

func (s *GRPCCollectorServer) IngestTrivyReport(ctx context.Context, req *pb.IngestRequest) (*pb.IngestResponse, error) {
	if req.GetClusterId() == "" {
		return nil, status.Error(codes.InvalidArgument, "cluster_id is required")
	}

	if err := s.service.IngestTrivyReport(ctx, req.GetClusterId(), req.GetReportData()); err != nil {
		return nil, status.Errorf(codes.Internal, "failed to ingest trivy report: %v", err)
	}

	return &pb.IngestResponse{Success: true, Message: "Report ingested successfully"}, nil
}

func (s *GRPCCollectorServer) IngestKyvernoReport(ctx context.Context, req *pb.IngestRequest) (*pb.IngestResponse, error) {
	if req.GetClusterId() == "" {
		return nil, status.Error(codes.InvalidArgument, "cluster_id is required")
	}

	if err := s.service.IngestKyvernoReport(ctx, req.GetClusterId(), req.GetReportData()); err != nil {
		return nil, status.Errorf(codes.Internal, "failed to ingest kyverno report: %v", err)
	}

	return &pb.IngestResponse{Success: true, Message: "Report ingested successfully"}, nil
}

func (s *GRPCCollectorServer) IngestFalcoEvent(ctx context.Context, req *pb.IngestRequest) (*pb.IngestResponse, error) {
	if req.GetClusterId() == "" {
		return nil, status.Error(codes.InvalidArgument, "cluster_id is required")
	}

	if err := s.service.IngestFalcoEvent(ctx, req.GetClusterId(), req.GetReportData()); err != nil {
		return nil, status.Errorf(codes.Internal, "failed to ingest falco event: %v", err)
	}

	return &pb.IngestResponse{Success: true, Message: "Event ingested successfully"}, nil
}

func (s *GRPCCollectorServer) IngestKubeBenchReport(ctx context.Context, req *pb.IngestRequest) (*pb.IngestResponse, error) {
	if req.GetClusterId() == "" {
		return nil, status.Error(codes.InvalidArgument, "cluster_id is required")
	}

	if err := s.service.IngestKubeBenchReport(ctx, req.GetClusterId(), req.GetReportData()); err != nil {
		return nil, status.Errorf(codes.Internal, "failed to ingest kubebench report: %v", err)
	}

	return &pb.IngestResponse{Success: true, Message: "Report ingested successfully"}, nil
}

func (s *GRPCCollectorServer) IngestGenericReport(ctx context.Context, req *pb.GenericIngestRequest) (*pb.IngestResponse, error) {
	if req.GetClusterId() == "" {
		return nil, status.Error(codes.InvalidArgument, "cluster_id is required")
	}
	if req.GetReportType() == "" {
		return nil, status.Error(codes.InvalidArgument, "report_type is required")
	}

	if err := s.service.IngestGenericReport(ctx, req.GetClusterId(), req.GetReportType(), req.GetReportData()); err != nil {
		return nil, status.Errorf(codes.Internal, "failed to ingest report: %v", err)
	}

	return &pb.IngestResponse{Success: true, Message: "Report ingested successfully"}, nil
}

func (s *GRPCCollectorServer) GetLatestPostureReport(ctx context.Context, req *pb.PostureRequest) (*pb.PostureResponse, error) {
	if req.GetClusterId() == "" {
		return nil, status.Error(codes.InvalidArgument, "cluster_id is required")
	}

	report, err := s.service.GetLatestPostureReport(ctx, req.GetClusterId())
	if err != nil {
		return nil, status.Errorf(codes.NotFound, "posture report not found: %v", err)
	}

	payload, err := json.Marshal(report)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to encode report: %v", err)
	}

	return &pb.PostureResponse{ClusterId: req.GetClusterId(), ReportData: payload}, nil
}

func (s *GRPCCollectorServer) GetPostureTrend(ctx context.Context, req *pb.TrendRequest) (*pb.TrendResponse, error) {
	if req.GetClusterId() == "" {
		return nil, status.Error(codes.InvalidArgument, "cluster_id is required")
	}

	start, end, err := parseTrendWindow(req.GetWindow(), req.GetStartTime(), req.GetEndTime())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid window: %v", err)
	}

	points, err := s.service.GetPostureTrend(ctx, req.GetClusterId(), start, end)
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

	return &pb.TrendResponse{ClusterId: req.GetClusterId(), Window: window, Points: responsePoints}, nil
}

func parseTrendWindow(window, startTime, endTime string) (time.Time, time.Time, error) {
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
