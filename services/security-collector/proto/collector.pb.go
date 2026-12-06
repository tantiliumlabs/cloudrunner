// Code generated manually for collector service; keep in sync with proto/collector.proto.
// protoc-gen-go version is not used in this repository.

package proto

import (
	context "context"
	sync "sync"

	grpc "google.golang.org/grpc"
	codes "google.golang.org/grpc/codes"
	status "google.golang.org/grpc/status"
	protoreflect "google.golang.org/protobuf/reflect/protoreflect"
	protoimpl "google.golang.org/protobuf/runtime/protoimpl"
)

const (
	_ = protoimpl.EnforceVersion(20 - protoimpl.MinVersion)
	_ = protoimpl.EnforceVersion(protoimpl.MaxVersion - 20)
)

// IngestRequest represents a standard ingestion request.
type IngestRequest struct {
	state         protoimpl.MessageState
	sizeCache     protoimpl.SizeCache
	unknownFields protoimpl.UnknownFields

	ClusterId  string `protobuf:"bytes,1,opt,name=cluster_id,json=clusterId,proto3" json:"cluster_id,omitempty"`
	ReportData []byte `protobuf:"bytes,2,opt,name=report_data,json=reportData,proto3" json:"report_data,omitempty"`
}

func (x *IngestRequest) Reset()         { *x = IngestRequest{} }
func (x *IngestRequest) String() string { return protoimpl.X.MessageStringOf(x) }
func (*IngestRequest) ProtoMessage()    {}

func (x *IngestRequest) ProtoReflect() protoreflect.Message {
	mi := &file_collector_proto_msgTypes[0]
	if protoimpl.UnsafeEnabled && x != nil {
		ms := protoimpl.X.MessageStateOf(protoimpl.Pointer(x))
		if ms.LoadMessageInfo() == nil {
			ms.StoreMessageInfo(mi)
		}
		return ms
	}
	return mi.MessageOf(x)
}

func (x *IngestRequest) GetClusterId() string {
	if x != nil {
		return x.ClusterId
	}
	return ""
}

func (x *IngestRequest) GetReportData() []byte {
	if x != nil {
		return x.ReportData
	}
	return nil
}

// GenericIngestRequest represents ingestion with report type.
type GenericIngestRequest struct {
	state         protoimpl.MessageState
	sizeCache     protoimpl.SizeCache
	unknownFields protoimpl.UnknownFields

	ClusterId  string `protobuf:"bytes,1,opt,name=cluster_id,json=clusterId,proto3" json:"cluster_id,omitempty"`
	ReportType string `protobuf:"bytes,2,opt,name=report_type,json=reportType,proto3" json:"report_type,omitempty"`
	ReportData []byte `protobuf:"bytes,3,opt,name=report_data,json=reportData,proto3" json:"report_data,omitempty"`
}

func (x *GenericIngestRequest) Reset()         { *x = GenericIngestRequest{} }
func (x *GenericIngestRequest) String() string { return protoimpl.X.MessageStringOf(x) }
func (*GenericIngestRequest) ProtoMessage()    {}

func (x *GenericIngestRequest) ProtoReflect() protoreflect.Message {
	mi := &file_collector_proto_msgTypes[1]
	if protoimpl.UnsafeEnabled && x != nil {
		ms := protoimpl.X.MessageStateOf(protoimpl.Pointer(x))
		if ms.LoadMessageInfo() == nil {
			ms.StoreMessageInfo(mi)
		}
		return ms
	}
	return mi.MessageOf(x)
}

func (x *GenericIngestRequest) GetClusterId() string {
	if x != nil {
		return x.ClusterId
	}
	return ""
}

func (x *GenericIngestRequest) GetReportType() string {
	if x != nil {
		return x.ReportType
	}
	return ""
}

func (x *GenericIngestRequest) GetReportData() []byte {
	if x != nil {
		return x.ReportData
	}
	return nil
}

// IngestResponse represents ingestion result.
type IngestResponse struct {
	state         protoimpl.MessageState
	sizeCache     protoimpl.SizeCache
	unknownFields protoimpl.UnknownFields

	Success bool   `protobuf:"varint,1,opt,name=success,proto3" json:"success,omitempty"`
	Message string `protobuf:"bytes,2,opt,name=message,proto3" json:"message,omitempty"`
}

func (x *IngestResponse) Reset()         { *x = IngestResponse{} }
func (x *IngestResponse) String() string { return protoimpl.X.MessageStringOf(x) }
func (*IngestResponse) ProtoMessage()    {}

func (x *IngestResponse) ProtoReflect() protoreflect.Message {
	mi := &file_collector_proto_msgTypes[2]
	if protoimpl.UnsafeEnabled && x != nil {
		ms := protoimpl.X.MessageStateOf(protoimpl.Pointer(x))
		if ms.LoadMessageInfo() == nil {
			ms.StoreMessageInfo(mi)
		}
		return ms
	}
	return mi.MessageOf(x)
}

func (x *IngestResponse) GetSuccess() bool {
	if x != nil {
		return x.Success
	}
	return false
}

func (x *IngestResponse) GetMessage() string {
	if x != nil {
		return x.Message
	}
	return ""
}

var File_collector_proto protoreflect.FileDescriptor

var file_collector_proto_rawDesc = []byte{}

var (
	file_collector_proto_msgTypes = make([]protoimpl.MessageInfo, 3)
	file_collector_proto_goTypes  = []interface{}{
		(*IngestRequest)(nil),
		(*GenericIngestRequest)(nil),
		(*IngestResponse)(nil),
	}
)

func init() {
	file_collector_proto_msgTypes[0].Exporter = func(v interface{}, i int) interface{} {
		switch v := v.(*IngestRequest); i {
		case 0:
			return &v.state
		case 1:
			return &v.sizeCache
		case 2:
			return &v.unknownFields
		default:
			return nil
		}
	}
	file_collector_proto_msgTypes[1].Exporter = func(v interface{}, i int) interface{} {
		switch v := v.(*GenericIngestRequest); i {
		case 0:
			return &v.state
		case 1:
			return &v.sizeCache
		case 2:
			return &v.unknownFields
		default:
			return nil
		}
	}
	file_collector_proto_msgTypes[2].Exporter = func(v interface{}, i int) interface{} {
		switch v := v.(*IngestResponse); i {
		case 0:
			return &v.state
		case 1:
			return &v.sizeCache
		case 2:
			return &v.unknownFields
		default:
			return nil
		}
	}
}

// CollectorServiceClient is the client API for CollectorService.
type CollectorServiceClient interface {
	IngestTrivyReport(ctx context.Context, in *IngestRequest, opts ...grpc.CallOption) (*IngestResponse, error)
	IngestKyvernoReport(ctx context.Context, in *IngestRequest, opts ...grpc.CallOption) (*IngestResponse, error)
	IngestFalcoEvent(ctx context.Context, in *IngestRequest, opts ...grpc.CallOption) (*IngestResponse, error)
	IngestKubeBenchReport(ctx context.Context, in *IngestRequest, opts ...grpc.CallOption) (*IngestResponse, error)
	IngestGenericReport(ctx context.Context, in *GenericIngestRequest, opts ...grpc.CallOption) (*IngestResponse, error)
}

type collectorServiceClient struct {
	cc grpc.ClientConnInterface
}

func NewCollectorServiceClient(cc grpc.ClientConnInterface) CollectorServiceClient {
	return &collectorServiceClient{cc}
}

func (c *collectorServiceClient) IngestTrivyReport(ctx context.Context, in *IngestRequest, opts ...grpc.CallOption) (*IngestResponse, error) {
	out := new(IngestResponse)
	err := c.cc.Invoke(ctx, "/collector.CollectorService/IngestTrivyReport", in, out, opts...)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (c *collectorServiceClient) IngestKyvernoReport(ctx context.Context, in *IngestRequest, opts ...grpc.CallOption) (*IngestResponse, error) {
	out := new(IngestResponse)
	err := c.cc.Invoke(ctx, "/collector.CollectorService/IngestKyvernoReport", in, out, opts...)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (c *collectorServiceClient) IngestFalcoEvent(ctx context.Context, in *IngestRequest, opts ...grpc.CallOption) (*IngestResponse, error) {
	out := new(IngestResponse)
	err := c.cc.Invoke(ctx, "/collector.CollectorService/IngestFalcoEvent", in, out, opts...)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (c *collectorServiceClient) IngestKubeBenchReport(ctx context.Context, in *IngestRequest, opts ...grpc.CallOption) (*IngestResponse, error) {
	out := new(IngestResponse)
	err := c.cc.Invoke(ctx, "/collector.CollectorService/IngestKubeBenchReport", in, out, opts...)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (c *collectorServiceClient) IngestGenericReport(ctx context.Context, in *GenericIngestRequest, opts ...grpc.CallOption) (*IngestResponse, error) {
	out := new(IngestResponse)
	err := c.cc.Invoke(ctx, "/collector.CollectorService/IngestGenericReport", in, out, opts...)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CollectorServiceServer is the server API for CollectorService.
type CollectorServiceServer interface {
	IngestTrivyReport(context.Context, *IngestRequest) (*IngestResponse, error)
	IngestKyvernoReport(context.Context, *IngestRequest) (*IngestResponse, error)
	IngestFalcoEvent(context.Context, *IngestRequest) (*IngestResponse, error)
	IngestKubeBenchReport(context.Context, *IngestRequest) (*IngestResponse, error)
	IngestGenericReport(context.Context, *GenericIngestRequest) (*IngestResponse, error)
	mustEmbedUnimplementedCollectorServiceServer()
}

// UnimplementedCollectorServiceServer provides forward compatibility.
type UnimplementedCollectorServiceServer struct{}

func (UnimplementedCollectorServiceServer) IngestTrivyReport(context.Context, *IngestRequest) (*IngestResponse, error) {
	return nil, status.Errorf(codes.Unimplemented, "method IngestTrivyReport not implemented")
}
func (UnimplementedCollectorServiceServer) IngestKyvernoReport(context.Context, *IngestRequest) (*IngestResponse, error) {
	return nil, status.Errorf(codes.Unimplemented, "method IngestKyvernoReport not implemented")
}
func (UnimplementedCollectorServiceServer) IngestFalcoEvent(context.Context, *IngestRequest) (*IngestResponse, error) {
	return nil, status.Errorf(codes.Unimplemented, "method IngestFalcoEvent not implemented")
}
func (UnimplementedCollectorServiceServer) IngestKubeBenchReport(context.Context, *IngestRequest) (*IngestResponse, error) {
	return nil, status.Errorf(codes.Unimplemented, "method IngestKubeBenchReport not implemented")
}
func (UnimplementedCollectorServiceServer) IngestGenericReport(context.Context, *GenericIngestRequest) (*IngestResponse, error) {
	return nil, status.Errorf(codes.Unimplemented, "method IngestGenericReport not implemented")
}
func (UnimplementedCollectorServiceServer) mustEmbedUnimplementedCollectorServiceServer() {}

// RegisterCollectorServiceServer registers the server with gRPC.
func RegisterCollectorServiceServer(s grpc.ServiceRegistrar, srv CollectorServiceServer) {
	s.RegisterService(&CollectorService_ServiceDesc, srv)
}

// CollectorService_ServiceDesc is the grpc.ServiceDesc for CollectorService service.
var CollectorService_ServiceDesc = grpc.ServiceDesc{
	ServiceName: "collector.CollectorService",
	HandlerType: (*CollectorServiceServer)(nil),
	Methods: []grpc.MethodDesc{
		{MethodName: "IngestTrivyReport", Handler: _CollectorService_IngestTrivyReport_Handler},
		{MethodName: "IngestKyvernoReport", Handler: _CollectorService_IngestKyvernoReport_Handler},
		{MethodName: "IngestFalcoEvent", Handler: _CollectorService_IngestFalcoEvent_Handler},
		{MethodName: "IngestKubeBenchReport", Handler: _CollectorService_IngestKubeBenchReport_Handler},
		{MethodName: "IngestGenericReport", Handler: _CollectorService_IngestGenericReport_Handler},
	},
	Streams:  []grpc.StreamDesc{},
	Metadata: "collector.proto",
}

func _CollectorService_IngestTrivyReport_Handler(srv interface{}, ctx context.Context, dec func(interface{}) error, interceptor grpc.UnaryServerInterceptor) (interface{}, error) {
	in := new(IngestRequest)
	if err := dec(in); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return srv.(CollectorServiceServer).IngestTrivyReport(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/collector.CollectorService/IngestTrivyReport"}
	handler := func(ctx context.Context, req interface{}) (interface{}, error) {
		return srv.(CollectorServiceServer).IngestTrivyReport(ctx, req.(*IngestRequest))
	}
	return interceptor(ctx, in, info, handler)
}

func _CollectorService_IngestKyvernoReport_Handler(srv interface{}, ctx context.Context, dec func(interface{}) error, interceptor grpc.UnaryServerInterceptor) (interface{}, error) {
	in := new(IngestRequest)
	if err := dec(in); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return srv.(CollectorServiceServer).IngestKyvernoReport(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/collector.CollectorService/IngestKyvernoReport"}
	handler := func(ctx context.Context, req interface{}) (interface{}, error) {
		return srv.(CollectorServiceServer).IngestKyvernoReport(ctx, req.(*IngestRequest))
	}
	return interceptor(ctx, in, info, handler)
}

func _CollectorService_IngestFalcoEvent_Handler(srv interface{}, ctx context.Context, dec func(interface{}) error, interceptor grpc.UnaryServerInterceptor) (interface{}, error) {
	in := new(IngestRequest)
	if err := dec(in); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return srv.(CollectorServiceServer).IngestFalcoEvent(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/collector.CollectorService/IngestFalcoEvent"}
	handler := func(ctx context.Context, req interface{}) (interface{}, error) {
		return srv.(CollectorServiceServer).IngestFalcoEvent(ctx, req.(*IngestRequest))
	}
	return interceptor(ctx, in, info, handler)
}

func _CollectorService_IngestKubeBenchReport_Handler(srv interface{}, ctx context.Context, dec func(interface{}) error, interceptor grpc.UnaryServerInterceptor) (interface{}, error) {
	in := new(IngestRequest)
	if err := dec(in); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return srv.(CollectorServiceServer).IngestKubeBenchReport(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/collector.CollectorService/IngestKubeBenchReport"}
	handler := func(ctx context.Context, req interface{}) (interface{}, error) {
		return srv.(CollectorServiceServer).IngestKubeBenchReport(ctx, req.(*IngestRequest))
	}
	return interceptor(ctx, in, info, handler)
}

func _CollectorService_IngestGenericReport_Handler(srv interface{}, ctx context.Context, dec func(interface{}) error, interceptor grpc.UnaryServerInterceptor) (interface{}, error) {
	in := new(GenericIngestRequest)
	if err := dec(in); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return srv.(CollectorServiceServer).IngestGenericReport(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/collector.CollectorService/IngestGenericReport"}
	handler := func(ctx context.Context, req interface{}) (interface{}, error) {
		return srv.(CollectorServiceServer).IngestGenericReport(ctx, req.(*GenericIngestRequest))
	}
	return interceptor(ctx, in, info, handler)
}

var file_collector_proto_once sync.Once

func file_collector_proto_init() {
	file_collector_proto_once.Do(func() {
		file_collector_proto_msgTypes[0].OneofWrappers = []interface{}{}
		file_collector_proto_msgTypes[1].OneofWrappers = []interface{}{}
		file_collector_proto_msgTypes[2].OneofWrappers = []interface{}{}
	})
}
