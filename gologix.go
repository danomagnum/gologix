// Package gologix talks to Allen-Bradley Logix controllers (and other EtherNet/IP devices) over CIP,
// and can act as a CIP target itself.
//
// The library is split into packages:
//
//   - client: connect to a controller and read, write, and browse its tags.
//   - server: act as a CIP target that other devices (or a controller's MSG instructions) talk to.
//   - consumer: consume a controller's produced tags. It uses both a client and a server.
//   - eip: the EtherNet/IP and CIP protocol pieces the others share: paths, items, types, statuses,
//     and packing Go values into Logix layouts.
//
// This package re-exports their public API under the names it has always had, so existing code
// keeps working. New code can use either this package or the subpackages directly.
package gologix

import (
	"bytes"
	"context"
	"io"

	"github.com/danomagnum/gologix/client"
	"github.com/danomagnum/gologix/consumer"
	"github.com/danomagnum/gologix/eip"
	"github.com/danomagnum/gologix/server"
)

// ---- eip ----

type CIPAddress = eip.CIPAddress
type CIPAttribute = eip.CIPAttribute
type CIPClass = eip.CIPClass
type CIPCommand = eip.CIPCommand
type CIPConnectionPoint = eip.CIPConnectionPoint
type CIPElectronicKey = eip.CIPElectronicKey
type CIPElement = eip.CIPElement
type CIPError = eip.CIPError
type CIPInstance = eip.CIPInstance
type CIPItem = eip.CIPItem
type CIPItemID = eip.CIPItemID
type CIPPort = eip.CIPPort
type CIPService = eip.CIPService
type CIPStatus = eip.CIPStatus
type CIPStatusError = eip.CIPStatusError
type CIPTagInfo = eip.CIPTagInfo
type CIPType = eip.CIPType
type DeviceType = eip.DeviceType
type EIPStatus = eip.EIPStatus
type EIPStatusError = eip.EIPStatusError
type GoLogixTypes = eip.GoLogixTypes
type KnownType = eip.KnownType
type Logger = eip.Logger
type LoggerInterface = eip.LoggerInterface
type LoggerInterfaceWith = eip.LoggerInterfaceWith
type Packable = eip.Packable
type PathBuilder = eip.PathBuilder
type Serializable = eip.Serializable
type ServiceCapabilityFlags = eip.ServiceCapabilityFlags
type Unpackable = eip.Unpackable
type VendorId = eip.VendorId

const CIPService_ApplyAttributes = eip.CIPService_ApplyAttributes
const CIPService_Create = eip.CIPService_Create
const CIPService_Delete = eip.CIPService_Delete
const CIPService_ErrorResponse = eip.CIPService_ErrorResponse
const CIPService_ExecuteDHPlus = eip.CIPService_ExecuteDHPlus
const CIPService_ExecutePCCC = eip.CIPService_ExecutePCCC
const CIPService_FindNextObjectInstance = eip.CIPService_FindNextObjectInstance
const CIPService_ForwardClose = eip.CIPService_ForwardClose
const CIPService_ForwardOpen = eip.CIPService_ForwardOpen
const CIPService_FragRead = eip.CIPService_FragRead
const CIPService_FragWrite = eip.CIPService_FragWrite
const CIPService_GetAttributeAll = eip.CIPService_GetAttributeAll
const CIPService_GetAttributeList = eip.CIPService_GetAttributeList
const CIPService_GetAttributeSingle = eip.CIPService_GetAttributeSingle
const CIPService_GetConnectionData = eip.CIPService_GetConnectionData
const CIPService_GetConnectionOwner = eip.CIPService_GetConnectionOwner
const CIPService_GetEnumString = eip.CIPService_GetEnumString
const CIPService_GetInstanceAttributeList = eip.CIPService_GetInstanceAttributeList
const CIPService_GetInstanceList = eip.CIPService_GetInstanceList
const CIPService_GetMember = eip.CIPService_GetMember
const CIPService_GetMemberList = eip.CIPService_GetMemberList
const CIPService_GroupSync = eip.CIPService_GroupSync
const CIPService_InsertMember = eip.CIPService_InsertMember
const CIPService_LargeForwardOpen = eip.CIPService_LargeForwardOpen
const CIPService_MultipleService = eip.CIPService_MultipleService
const CIPService_NOP = eip.CIPService_NOP
const CIPService_Read = eip.CIPService_Read
const CIPService_RemoveMember = eip.CIPService_RemoveMember
const CIPService_RemoveTagFromBuffer = eip.CIPService_RemoveTagFromBuffer
const CIPService_Reset = eip.CIPService_Reset
const CIPService_Restore = eip.CIPService_Restore
const CIPService_Save = eip.CIPService_Save
const CIPService_ScatteredRead = eip.CIPService_ScatteredRead
const CIPService_ScatteredWrite = eip.CIPService_ScatteredWrite
const CIPService_SetAttributeAll = eip.CIPService_SetAttributeAll
const CIPService_SetAttributeList = eip.CIPService_SetAttributeList
const CIPService_SetAttributeSingle = eip.CIPService_SetAttributeSingle
const CIPService_SetMember = eip.CIPService_SetMember
const CIPService_Start = eip.CIPService_Start
const CIPService_Stop = eip.CIPService_Stop
const CIPService_Write = eip.CIPService_Write
const CIPStatus_AlreadyInRequestedMode = eip.CIPStatus_AlreadyInRequestedMode
const CIPStatus_AttributeListError = eip.CIPStatus_AttributeListError
const CIPStatus_AttributeNotGettable = eip.CIPStatus_AttributeNotGettable
const CIPStatus_AttributeNotSettable = eip.CIPStatus_AttributeNotSettable
const CIPStatus_AttributeNotSupported = eip.CIPStatus_AttributeNotSupported
const CIPStatus_BufferOverflow = eip.CIPStatus_BufferOverflow
const CIPStatus_ConnectionFailure = eip.CIPStatus_ConnectionFailure
const CIPStatus_ConnectionLost = eip.CIPStatus_ConnectionLost
const CIPStatus_DeviceStateConflict = eip.CIPStatus_DeviceStateConflict
const CIPStatus_EmbeddedServiceError = eip.CIPStatus_EmbeddedServiceError
const CIPStatus_FragmentationOfMessage = eip.CIPStatus_FragmentationOfMessage
const CIPStatus_Group2OnlyServerGeneralFailure = eip.CIPStatus_Group2OnlyServerGeneralFailure
const CIPStatus_InvalidAttributeValue = eip.CIPStatus_InvalidAttributeValue
const CIPStatus_InvalidAttributeValueList = eip.CIPStatus_InvalidAttributeValueList
const CIPStatus_InvalidMemberID = eip.CIPStatus_InvalidMemberID
const CIPStatus_InvalidParameter = eip.CIPStatus_InvalidParameter
const CIPStatus_InvalidParameterValue = eip.CIPStatus_InvalidParameterValue
const CIPStatus_InvalidReplyReceived = eip.CIPStatus_InvalidReplyReceived
const CIPStatus_KeyFailure = eip.CIPStatus_KeyFailure
const CIPStatus_MemberNotSettable = eip.CIPStatus_MemberNotSettable
const CIPStatus_MessageFormatError = eip.CIPStatus_MessageFormatError
const CIPStatus_MissingAttributeListEntry = eip.CIPStatus_MissingAttributeListEntry
const CIPStatus_NoStoredAttributeData = eip.CIPStatus_NoStoredAttributeData
const CIPStatus_NotEnoughData = eip.CIPStatus_NotEnoughData
const CIPStatus_OK = eip.CIPStatus_OK
const CIPStatus_ObjectAlreadyExists = eip.CIPStatus_ObjectAlreadyExists
const CIPStatus_ObjectDoesNotExist = eip.CIPStatus_ObjectDoesNotExist
const CIPStatus_ObjectStateConflict = eip.CIPStatus_ObjectStateConflict
const CIPStatus_PartialTransfer = eip.CIPStatus_PartialTransfer
const CIPStatus_PathDestinationUnknown = eip.CIPStatus_PathDestinationUnknown
const CIPStatus_PathSegmentError = eip.CIPStatus_PathSegmentError
const CIPStatus_PathSizeInvalid = eip.CIPStatus_PathSizeInvalid
const CIPStatus_PrivilegeViolation = eip.CIPStatus_PrivilegeViolation
const CIPStatus_ReplyDataTooLarge = eip.CIPStatus_ReplyDataTooLarge
const CIPStatus_ResourceUnavailable = eip.CIPStatus_ResourceUnavailable
const CIPStatus_RoutingFailureReqTooLarge = eip.CIPStatus_RoutingFailureReqTooLarge
const CIPStatus_RoutingFailureRespTooLarge = eip.CIPStatus_RoutingFailureRespTooLarge
const CIPStatus_ServiceFragmentation = eip.CIPStatus_ServiceFragmentation
const CIPStatus_ServiceNotSupported = eip.CIPStatus_ServiceNotSupported
const CIPStatus_StoreOperationFailure = eip.CIPStatus_StoreOperationFailure
const CIPStatus_TooMuchData = eip.CIPStatus_TooMuchData
const CIPStatus_UnexpectedAttribInList = eip.CIPStatus_UnexpectedAttribInList
const CIPStatus_UnknownModbusError = eip.CIPStatus_UnknownModbusError
const CIPStatus_VendorSpecificError = eip.CIPStatus_VendorSpecificError
const CIPStatus_WriteOnceValueOrMedium = eip.CIPStatus_WriteOnceValueOrMedium
const CIPTypeBOOL = eip.CIPTypeBOOL
const CIPTypeBYTE = eip.CIPTypeBYTE
const CIPTypeDATE = eip.CIPTypeDATE
const CIPTypeDATETIME = eip.CIPTypeDATETIME
const CIPTypeDINT = eip.CIPTypeDINT
const CIPTypeDWORD = eip.CIPTypeDWORD
const CIPTypeENGUNIT = eip.CIPTypeENGUNIT
const CIPTypeEPATH = eip.CIPTypeEPATH
const CIPTypeFTIME = eip.CIPTypeFTIME
const CIPTypeINT = eip.CIPTypeINT
const CIPTypeITIME = eip.CIPTypeITIME
const CIPTypeLINT = eip.CIPTypeLINT
const CIPTypeLREAL = eip.CIPTypeLREAL
const CIPTypeLTIME = eip.CIPTypeLTIME
const CIPTypeLWORD = eip.CIPTypeLWORD
const CIPTypeREAL = eip.CIPTypeREAL
const CIPTypeSINT = eip.CIPTypeSINT
const CIPTypeSTIME = eip.CIPTypeSTIME
const CIPTypeSTRING = eip.CIPTypeSTRING
const CIPTypeSTRING_SHORT = eip.CIPTypeSTRING_SHORT
const CIPTypeSTRING_UNKNOWN = eip.CIPTypeSTRING_UNKNOWN
const CIPTypeSTRING_UNKNOWN2 = eip.CIPTypeSTRING_UNKNOWN2
const CIPTypeSTRING_UNKNOWN3 = eip.CIPTypeSTRING_UNKNOWN3
const CIPTypeStruct = eip.CIPTypeStruct
const CIPTypeTIMEOFDAY = eip.CIPTypeTIMEOFDAY
const CIPTypeTIMEOFDAY2 = eip.CIPTypeTIMEOFDAY2
const CIPTypeUDINT = eip.CIPTypeUDINT
const CIPTypeUINT = eip.CIPTypeUINT
const CIPTypeULINT = eip.CIPTypeULINT
const CIPTypeUSINT = eip.CIPTypeUSINT
const CIPTypeUTIME = eip.CIPTypeUTIME
const CIPTypeUnknown = eip.CIPTypeUnknown
const CIPTypeWORD = eip.CIPTypeWORD
const CipObject_AckHandler = eip.CipObject_AckHandler
const CipObject_AnalogGroup = eip.CipObject_AnalogGroup
const CipObject_AnalogInputGroup = eip.CipObject_AnalogInputGroup
const CipObject_AnalogInputPoint = eip.CipObject_AnalogInputPoint
const CipObject_AnalogOutputGroup = eip.CipObject_AnalogOutputGroup
const CipObject_AnalogOutputPoint = eip.CipObject_AnalogOutputPoint
const CipObject_Assembly = eip.CipObject_Assembly
const CipObject_BaseEnergy = eip.CipObject_BaseEnergy
const CipObject_BaseSwitch = eip.CipObject_BaseSwitch
const CipObject_BlockSequencer = eip.CipObject_BlockSequencer
const CipObject_CommandBlock = eip.CipObject_CommandBlock
const CipObject_CompoNetLink = eip.CipObject_CompoNetLink
const CipObject_CompoNetRepeater = eip.CipObject_CompoNetRepeater
const CipObject_Connection = eip.CipObject_Connection
const CipObject_ConnectionConfig = eip.CipObject_ConnectionConfig
const CipObject_ConnectionManager = eip.CipObject_ConnectionManager
const CipObject_ControlNet = eip.CipObject_ControlNet
const CipObject_ControlNetKeeper = eip.CipObject_ControlNetKeeper
const CipObject_ControlNetScheduling = eip.CipObject_ControlNetScheduling
const CipObject_ControlSupervisor = eip.CipObject_ControlSupervisor
const CipObject_ControllerInfo = eip.CipObject_ControllerInfo
const CipObject_DLR = eip.CipObject_DLR
const CipObject_DPIDevice = eip.CipObject_DPIDevice
const CipObject_DPIFault = eip.CipObject_DPIFault
const CipObject_DPIParams = eip.CipObject_DPIParams
const CipObject_DataTable = eip.CipObject_DataTable
const CipObject_DeviceNet = eip.CipObject_DeviceNet
const CipObject_DiscreteGroup = eip.CipObject_DiscreteGroup
const CipObject_DiscreteInputGroup = eip.CipObject_DiscreteInputGroup
const CipObject_DiscreteInputPoint = eip.CipObject_DiscreteInputPoint
const CipObject_DiscreteOutputGroup = eip.CipObject_DiscreteOutputGroup
const CipObject_DiscreteOutputPoint = eip.CipObject_DiscreteOutputPoint
const CipObject_Drive = eip.CipObject_Drive
const CipObject_ElectricalEnergy = eip.CipObject_ElectricalEnergy
const CipObject_EthernetLink = eip.CipObject_EthernetLink
const CipObject_EventLog = eip.CipObject_EventLog
const CipObject_File = eip.CipObject_File
const CipObject_Group = eip.CipObject_Group
const CipObject_IOClass = eip.CipObject_IOClass
const CipObject_Identity = eip.CipObject_Identity
const CipObject_MessageRouter = eip.CipObject_MessageRouter
const CipObject_Messages = eip.CipObject_Messages
const CipObject_Modbus = eip.CipObject_Modbus
const CipObject_ModbusSerial = eip.CipObject_ModbusSerial
const CipObject_MotionAxis = eip.CipObject_MotionAxis
const CipObject_MotorData = eip.CipObject_MotorData
const CipObject_NonElectricalEnergy = eip.CipObject_NonElectricalEnergy
const CipObject_OriginatorConnList = eip.CipObject_OriginatorConnList
const CipObject_Overload = eip.CipObject_Overload
const CipObject_PCCC = eip.CipObject_PCCC
const CipObject_PRPNodesTable = eip.CipObject_PRPNodesTable
const CipObject_ParallelRedundancyProtocol = eip.CipObject_ParallelRedundancyProtocol
const CipObject_Parameter = eip.CipObject_Parameter
const CipObject_ParameterGroup = eip.CipObject_ParameterGroup
const CipObject_Port = eip.CipObject_Port
const CipObject_PositionControlSupervisor = eip.CipObject_PositionControlSupervisor
const CipObject_PositionController = eip.CipObject_PositionController
const CipObject_PositionSensor = eip.CipObject_PositionSensor
const CipObject_PowerCurtailment = eip.CipObject_PowerCurtailment
const CipObject_PowerManagement = eip.CipObject_PowerManagement
const CipObject_PresenceSensing = eip.CipObject_PresenceSensing
const CipObject_Programs = eip.CipObject_Programs
const CipObject_QoS = eip.CipObject_QoS
const CipObject_RSTPBridge = eip.CipObject_RSTPBridge
const CipObject_RSTPPort = eip.CipObject_RSTPPort
const CipObject_Register = eip.CipObject_Register
const CipObject_RunMode = eip.CipObject_RunMode
const CipObject_SAnalogActuator = eip.CipObject_SAnalogActuator
const CipObject_SAnalogSensor = eip.CipObject_SAnalogSensor
const CipObject_SDeviceSupervisor = eip.CipObject_SDeviceSupervisor
const CipObject_SERCOSIIILink = eip.CipObject_SERCOSIIILink
const CipObject_SGasCalibration = eip.CipObject_SGasCalibration
const CipObject_SNMP = eip.CipObject_SNMP
const CipObject_SPartialPressure = eip.CipObject_SPartialPressure
const CipObject_SSensorCalibration = eip.CipObject_SSensorCalibration
const CipObject_SSingleStageController = eip.CipObject_SSingleStageController
const CipObject_SafetyAnalogInputGroup = eip.CipObject_SafetyAnalogInputGroup
const CipObject_SafetyAnalogInputPoint = eip.CipObject_SafetyAnalogInputPoint
const CipObject_SafetyDiscreteInputGroup = eip.CipObject_SafetyDiscreteInputGroup
const CipObject_SafetyDiscreteInputPoint = eip.CipObject_SafetyDiscreteInputPoint
const CipObject_SafetyDiscreteOutputGroup = eip.CipObject_SafetyDiscreteOutputGroup
const CipObject_SafetyDiscreteOutputPoint = eip.CipObject_SafetyDiscreteOutputPoint
const CipObject_SafetyDualChannelAnalogInput = eip.CipObject_SafetyDualChannelAnalogInput
const CipObject_SafetyDualChannelFeedback = eip.CipObject_SafetyDualChannelFeedback
const CipObject_SafetyDualChannelOutput = eip.CipObject_SafetyDualChannelOutput
const CipObject_SafetyFeedback = eip.CipObject_SafetyFeedback
const CipObject_SafetyLimitFunctions = eip.CipObject_SafetyLimitFunctions
const CipObject_SafetyStopFunctions = eip.CipObject_SafetyStopFunctions
const CipObject_SafetySupervisor = eip.CipObject_SafetySupervisor
const CipObject_SafetyValidator = eip.CipObject_SafetyValidator
const CipObject_Selection = eip.CipObject_Selection
const CipObject_SoftStart = eip.CipObject_SoftStart
const CipObject_Symbol = eip.CipObject_Symbol
const CipObject_TCPIP = eip.CipObject_TCPIP
const CipObject_TIME = eip.CipObject_TIME
const CipObject_TargetConnectionList = eip.CipObject_TargetConnectionList
const CipObject_Template = eip.CipObject_Template
const CipObject_TimeSync = eip.CipObject_TimeSync
const CipObject_TripPoint = eip.CipObject_TripPoint
const EIPStatus_IncorrectData = eip.EIPStatus_IncorrectData
const EIPStatus_InsufficientMemory = eip.EIPStatus_InsufficientMemory
const EIPStatus_InvalidCommand = eip.EIPStatus_InvalidCommand
const EIPStatus_InvalidLength = eip.EIPStatus_InvalidLength
const EIPStatus_InvalidSession = eip.EIPStatus_InvalidSession
const EIPStatus_Success = eip.EIPStatus_Success
const EIPStatus_UnsupportedRev = eip.EIPStatus_UnsupportedRev
const ServiceCapabilityFlag_CipEncapsulation = eip.ServiceCapabilityFlag_CipEncapsulation
const ServiceCapabilityFlag_SupportsClass1UDP = eip.ServiceCapabilityFlag_SupportsClass1UDP

// GoVarToCIPType is eip.GoVarToCIPType.
func GoVarToCIPType(T any) (CIPType, int) {
	return eip.GoVarToCIPType(T)
}

// NewLogger is eip.NewLogger.
func NewLogger() LoggerInterface {
	return eip.NewLogger()
}

// NewPathBuilder is eip.NewPathBuilder.
func NewPathBuilder() *PathBuilder {
	return eip.NewPathBuilder()
}

// Pack is eip.Pack.
func Pack(w io.Writer, data any) (int, error) {
	return eip.Pack(w, data)
}

// ParsePath is eip.ParsePath.
func ParsePath(path string) (*bytes.Buffer, error) {
	return eip.ParsePath(path)
}

// Serialize is eip.Serialize.
func Serialize(strs ...any) (*bytes.Buffer, error) {
	return eip.Serialize(strs...)
}

// SizeOf is eip.SizeOf.
func SizeOf(strs ...any) int {
	return eip.SizeOf(strs...)
}

// TypeEncode is eip.TypeEncode.
func TypeEncode(data any) (string, uint16, error) {
	return eip.TypeEncode(data)
}

// Unpack is eip.Unpack.
func Unpack(r io.Reader, data any) (int, error) {
	return eip.Unpack(r, data)
}

// ---- client ----

type CIPListService = client.CIPListService
type Client = client.Client
type Controller = client.Controller
type DataTableBuffer = client.DataTableBuffer
type DataTableBufferTag = client.DataTableBufferTag
type KnownProgram = client.KnownProgram
type KnownTag = client.KnownTag
type TagDef = client.TagDef
type TagGroup = client.TagGroup
type TagGroupResult = client.TagGroupResult
type TagInfo = client.TagInfo
type UDTDescriptor = client.UDTDescriptor
type UDTMemberDescriptor = client.UDTMemberDescriptor

// NewClient is client.New.
func NewClient(target string) *Client {
	return client.New(target)
}

// NewTagGroup is client.NewTagGroup.
func NewTagGroup(defs ...TagDef) *TagGroup {
	return client.NewTagGroup(defs...)
}

// ReadPacked is client.ReadPacked.
func ReadPacked[T any](c *Client, tag string) (T, error) {
	return client.ReadPacked[T](c, tag)
}

// ---- server ----

type AttributeProvider = server.AttributeProvider
type CIPEndpoint = server.CIPEndpoint
type IOChannelProvider[Tin any, Tout any] = server.IOChannelProvider[Tin, Tout]
type IOHandler = server.IOHandler
type IOProvider[Tin any, Tout any] = server.IOProvider[Tin, Tout]
type Instanceable = server.Instanceable
type MapTagProvider = server.MapTagProvider
type PathRouter = server.PathRouter
type Server = server.Server
type ServerTagInfo = server.ServerTagInfo
type TagLister = server.TagLister
type TagProvider = server.TagProvider

var ErrAttributeNotSettable = server.ErrAttributeNotSettable
var ErrAttributeNotSupported = server.ErrAttributeNotSupported
var ErrInstanceNotFound = server.ErrInstanceNotFound
var ErrInvalidAttributeValue = server.ErrInvalidAttributeValue
var ErrServerClosed = server.ErrServerClosed

// NewRouter is server.NewRouter.
func NewRouter() *PathRouter {
	return server.NewRouter()
}

// NewServer is server.New.
func NewServer(r *PathRouter) *Server {
	return server.New(r)
}

// ---- consumer ----

type ConsumeOptions = consumer.ConsumeOptions
type ConsumedData = consumer.ConsumedData
type Subscription[T any] = consumer.Subscription[T]

var ErrConsumeTimeout = consumer.ErrConsumeTimeout

// Consume is consumer.Consume.
func Consume[T any](ctx context.Context, c *Client, srv *Server, tag string, opts ConsumeOptions) (*Subscription[T], error) {
	return consumer.Consume[T](ctx, c, srv, tag, opts)
}

// ConsumeKnown is consumer.ConsumeKnown.
func ConsumeKnown(ctx context.Context, c *Client, srv *Server, tag KnownTag, opts ConsumeOptions) (*Subscription[map[string]any], error) {
	return consumer.ConsumeKnown(ctx, c, srv, tag, opts)
}

// ConsumeRaw is consumer.ConsumeRaw.
func ConsumeRaw(ctx context.Context, c *Client, srv *Server, tag string, size int, opts ConsumeOptions) (*Subscription[ConsumedData], error) {
	return consumer.ConsumeRaw(ctx, c, srv, tag, size, opts)
}
