package localcell

import "strings"

// The coordinator's plan, judgement and evidence stay in live.go. Its Live and
// live prefixes reserve types, reasons and helpers alongside these entry names.
var updateLiveProbeNames = strings.Fields(`
AddressFingerprint BeforeIntent BeforeCommit NewLiveJudge ReadLiveEvidence validProofFingerprint switchClaimed ask
`)

// The live judgement reads caller-supplied bytes and times.
var updateLiveProbeImports = strings.Fields(`
bytes crypto/sha256 encoding/base64 encoding/json github.com/witwave-ai/witself/internal/localcell/update io math time
`)

// The switch gate is private to the coordinator's unused driver.
var updateProbeSwitchNames = strings.Fields(`
NewSwitchGate SwitchGate switchGate errSwitchProof SwitchPublication SwitchUnproved SwitchNotReplaced SwitchReplaced nextSwitch
SwitchNext SwitchStopHere SwitchGiveUp SwitchCommit SwitchForward SwitchHold SwitchProof Resolve Abandon Release
`)

var updateProbeSwitchLinuxImports = strings.Fields(`
context github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix os sync sync/atomic time
`)

// The order can construct the supplier. Its internals stay in the dial file.
var updateProbeSupplierNames = [...]string{
	"Dial", "DialInput", "dialProbe", "probeDialError", "errProbeDial", "probeConnString", "probeSocket", "probeNode", "probePeer", "probePostmaster", "probeProcess",
	"probeStartupConn", "probeStartupReader", "probeBufferedConn",
	"migrationConfig", "probeBackend", "probeConfig",
}

var updateProbeOrderFiles = [...]string{
	updateProbeOrder, updateProbeOrderLinux, updateProbeOrderOther,
}

var updateProbeOrderNames = [...]string{
	"ProgramConnection", "programOrder", "orderArg", "orderEnv", "orderVersion", "maxOrderSize",
	"decodeProgramOrder", "orderText", "programOrderError", "errProgramOrder", "openProgramDirectory",
	"buildProgramOrder", "programOrderReader", "migrationOrder", "runMigration",
}

// packageReferencesGuarded is the closed guarded set, by declaration. Openers
// open or read a name and can wait on or follow what stands there, or return a
// handle no check has seen; escape hatches reach code by value, name or
// address; writers and removers create, write, truncate, rename, link, change
// the mode, owner, times or attributes of, or remove a name or what a handle
// refers to, then the package's own that do so, or pass on or build from what
// they are given the name they write, create or remove. Each is refused
// wherever packageReferencesList does not list it, and a guarded method also
// where a value converted to an interface supplies it. A
// package no file imports needs no name here: its import is refused.
var packageReferencesGuarded = strings.Fields(`
os.Open os.OpenFile os.Create os.CreateTemp os.ReadFile os.WriteFile os.ReadDir os.DirFS os.OpenRoot os.OpenInRoot os.NewFile os.MkdirTemp
(*os.Root).Open (*os.Root).OpenFile (*os.Root).Create (*os.Root).ReadFile (*os.Root).WriteFile (*os.Root).OpenRoot (*os.Root).FS
io/ioutil.ReadFile io/ioutil.WriteFile io/ioutil.ReadDir io/ioutil.TempFile io/ioutil.TempDir
io/fs.ReadFile io/fs.ReadDir io/fs.WalkDir io/fs.Glob io/fs.Sub io/fs.Stat io/fs.Lstat io/fs.ReadLink
path/filepath.Walk path/filepath.WalkDir path/filepath.Glob path/filepath.EvalSymlinks
syscall.Open syscall.Openat syscall.Creat syscall.CreateFile
golang.org/x/sys/unix.Open golang.org/x/sys/unix.Openat golang.org/x/sys/unix.Openat2 golang.org/x/sys/unix.Creat
golang.org/x/sys/windows.CreateFile golang.org/x/sys/windows.Open
net/http.Dir net/http.ServeFile net/http.FileServer net/http.FS net/http.ServeFileFS net/http.FileServerFS
github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateOpenFile github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateOpenSnapshot github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateValidateSnapshot github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateCreateTemp
github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivatePostgresOpen github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivatePostgresRead github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateBeneathWriter
github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateOpenRoot github.com/witwave-ai/witself/internal/runtimeconfig.OpenSpoolRoot
github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateHold github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateHoldPath github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateNameIdentity github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateOpenFlush
openPrivateFile openPrivateReader openPrivateWriter openPlainReader openPostgresReader readPrivateFile readPostgresFile createPrivateTemp
openLockFile openRegular openRegularBy openRegularWriter readRegular openServiceRecord openAdmissionRecord openWindowsServiceSnapshot readServiceRecordJSON readManifestJSON readManifestBy readWindowsTaskRecord readJSON readMaintenanceFenceJSON (*Cell).RemovalAllows (*Cell).RemovalBegun (*Cell).readUpdateMark
(*Cell).observePostmaster (*Cell).postmaster (*Cell).checkOldPostmaster
syncDirectory installPostgresSyncForTest (*Cell).openCheckpointSource (*Cell).holdCheckpoint (*Cell).holdRecovery
(reflect.Value).Call (reflect.Value).CallSlice (reflect.Value).Method (reflect.Value).MethodByName (reflect.Type).Method (reflect.Type).MethodByName
unsafe.Pointer unsafe.Add unsafe.Slice unsafe.String unsafe.StringData unsafe.SliceData
golang.org/x/sys/windows.NewLazySystemDLL golang.org/x/sys/windows.NewLazyDLL golang.org/x/sys/windows.LoadDLL golang.org/x/sys/windows.MustLoadDLL
(*golang.org/x/sys/windows.LazyDLL).NewProc (*golang.org/x/sys/windows.DLL).FindProc (*golang.org/x/sys/windows.LazyProc).Call (*golang.org/x/sys/windows.Proc).Call
syscall.Exec syscall.Syscall syscall.Syscall6 syscall.Syscall9 syscall.Syscall12 syscall.Syscall15 syscall.SyscallN syscall.RawSyscall syscall.RawSyscall6
golang.org/x/sys/unix.Syscall golang.org/x/sys/unix.Syscall6 golang.org/x/sys/unix.RawSyscall golang.org/x/sys/unix.RawSyscall6 golang.org/x/sys/unix.SyscallNoError golang.org/x/sys/unix.RawSyscallNoError
golang.org/x/sys/unix.PidfdOpen golang.org/x/sys/unix.PidfdSendSignal golang.org/x/sys/unix.GetsockoptUcred
golang.org/x/sys/unix.Kill syscall.Kill golang.org/x/sys/unix.Ppoll
(*github.com/witwave-ai/witself/internal/localcell/update/probe.UpdateLink).SendGrant (*github.com/witwave-ai/witself/internal/localcell/update/probe.UpdateLink).VerifyEndpoint (*github.com/witwave-ai/witself/internal/localcell/update/probe.UpdateLink).SendMigrationGrant (*github.com/witwave-ai/witself/internal/localcell/update/probe.UpdateLink).ReceiveMigrationAnswer
(*github.com/witwave-ai/witself/internal/localcell/update/probe.UpdateLink).ReceiveAnswer (updateLaunchedProcess).sendUpdateProofGrant
github.com/witwave-ai/witself/internal/localcell/update/probe.NewLink github.com/witwave-ai/witself/internal/localcell/update/probe.BuildMigrationOrder
github.com/witwave-ai/witself/internal/localcell/update/probe.UpdateLink github.com/witwave-ai/witself/internal/localcell/update/probe.Grant (updateLaunchedProcess).verifyUpdateProofPeer
github.com/witwave-ai/witself/internal/localcell/update/probe.NewSwitchGate github.com/witwave-ai/witself/internal/localcell/update/probe.SwitchGate github.com/witwave-ai/witself/internal/localcell/update/probe.ReadLiveEvidence
net.Dial net.DialTimeout net.DialUnix (*net.Dialer).Dial (*net.Dialer).DialContext net.Listen net.ListenUnix net.ListenUnixgram net.ListenPacket (*net.ListenConfig).Listen
net/http.ListenAndServeTLS net/http.ServeTLS (*net/http.Server).ListenAndServeTLS (*net/http.Server).ServeTLS
golang.org/x/sys/unix.OpenTree golang.org/x/sys/unix.NameToHandleAt golang.org/x/sys/unix.OpenByHandleAt golang.org/x/sys/unix.Syscall9
golang.org/x/sys/windows.NtCreateFile golang.org/x/sys/windows.NtCreateNamedPipeFile golang.org/x/sys/windows.FindFirstFile golang.org/x/sys/windows.CreateNamedPipe golang.org/x/sys/windows.FindFirstChangeNotification
golang.org/x/sys/windows.LoadLibrary golang.org/x/sys/windows.LoadLibraryEx golang.org/x/sys/windows.GetProcAddress (*golang.org/x/sys/windows.DLL).MustFindProc
syscall.FindFirstFile syscall.Syscall18 syscall.AllThreadsSyscall syscall.AllThreadsSyscall6 syscall.NewLazyDLL syscall.LoadDLL syscall.MustLoadDLL syscall.LoadLibrary syscall.GetProcAddress
(*syscall.LazyDLL).NewProc (*syscall.DLL).FindProc (*syscall.DLL).MustFindProc (*syscall.LazyProc).Call (*syscall.Proc).Call
reflect.NewAt reflect.SliceAt (reflect.Value).UnsafePointer (reflect.Value).UnsafeAddr
os.Chmod os.Chown os.Chtimes os.CopyFS os.Lchown os.Link os.Mkdir os.MkdirAll os.Remove os.RemoveAll os.Rename os.Symlink os.Truncate
(*os.File).Chmod (*os.File).Chown (*os.File).ReadFrom (*os.File).Truncate (*os.File).Write (*os.File).WriteAt (*os.File).WriteString (*net.ListenConfig).ListenPacket (*net.UnixListener).SetUnlinkOnClose
(*net.Dialer).DialUnix (*net.UnixListener).Close (*net/http.Request).FormFile (*net/http.Request).FormValue (*net/http.Request).ParseMultipartForm
(*net/http.Request).PostFormValue (*mime/multipart.Form).RemoveAll (*mime/multipart.Reader).ReadForm
(*os.Root).Chmod (*os.Root).Chown (*os.Root).Chtimes (*os.Root).Lchown (*os.Root).Link (*os.Root).Mkdir (*os.Root).MkdirAll (*os.Root).Remove (*os.Root).RemoveAll (*os.Root).Rename (*os.Root).Symlink
syscall.Bind syscall.Chflags syscall.Chmod syscall.Chown syscall.CreateDirectory syscall.CreateFileMapping syscall.CreateHardLink syscall.CreateSymbolicLink syscall.DeleteFile syscall.DeviceIoControl syscall.Exchangedata syscall.Fallocate syscall.Fchflags syscall.Fchmod
syscall.Fchmodat syscall.Fchown syscall.Fchownat syscall.Ftruncate syscall.Futimes syscall.Futimesat syscall.Lchown syscall.Link syscall.MapViewOfFile syscall.Mkdir syscall.Mkdirat syscall.Mkfifo syscall.Mknod syscall.Mknodat syscall.Mmap syscall.Mount syscall.MoveFile
syscall.PivotRoot syscall.Pwrite syscall.RemoveDirectory syscall.Removexattr syscall.Rename syscall.Renameat syscall.Rmdir syscall.Sendfile syscall.SetEndOfFile syscall.SetFileAttributes syscall.SetFileTime syscall.Setxattr syscall.Splice syscall.Symlink syscall.Tee
syscall.Truncate syscall.Undelete syscall.Unlink syscall.Unlinkat syscall.Unmount syscall.Utime syscall.Utimes syscall.UtimesNano syscall.Write syscall.WriteFile
syscall.Acct syscall.CertOpenStore syscall.Madvise
golang.org/x/sys/unix.Bind golang.org/x/sys/unix.Chflags golang.org/x/sys/unix.Chmod golang.org/x/sys/unix.Chown golang.org/x/sys/unix.Clonefile golang.org/x/sys/unix.Clonefileat golang.org/x/sys/unix.CopyFileRange golang.org/x/sys/unix.Exchangedata
golang.org/x/sys/unix.Fallocate golang.org/x/sys/unix.Fchflags golang.org/x/sys/unix.Fchmod golang.org/x/sys/unix.Fchmodat golang.org/x/sys/unix.Fchown golang.org/x/sys/unix.Fchownat golang.org/x/sys/unix.Fclonefileat golang.org/x/sys/unix.Fremovexattr
golang.org/x/sys/unix.Fsetxattr golang.org/x/sys/unix.Ftruncate golang.org/x/sys/unix.Futimes golang.org/x/sys/unix.Futimesat golang.org/x/sys/unix.IoctlFileClone golang.org/x/sys/unix.IoctlFileCloneRange golang.org/x/sys/unix.Lchown golang.org/x/sys/unix.Link
golang.org/x/sys/unix.Linkat golang.org/x/sys/unix.Lremovexattr golang.org/x/sys/unix.Lsetxattr golang.org/x/sys/unix.Lutimes golang.org/x/sys/unix.Mkdir golang.org/x/sys/unix.Mkdirat golang.org/x/sys/unix.Mkfifo golang.org/x/sys/unix.Mkfifoat
golang.org/x/sys/unix.Mknod golang.org/x/sys/unix.Mknodat golang.org/x/sys/unix.Mmap golang.org/x/sys/unix.MmapPtr golang.org/x/sys/unix.Mount golang.org/x/sys/unix.MountSetattr golang.org/x/sys/unix.MoveMount golang.org/x/sys/unix.PivotRoot golang.org/x/sys/unix.Pwrite
golang.org/x/sys/unix.Pwritev golang.org/x/sys/unix.Pwritev2 golang.org/x/sys/unix.Removexattr golang.org/x/sys/unix.Rename golang.org/x/sys/unix.Renameat golang.org/x/sys/unix.Renameat2 golang.org/x/sys/unix.RenameatxNp golang.org/x/sys/unix.RenamexNp
golang.org/x/sys/unix.Rmdir golang.org/x/sys/unix.Sendfile golang.org/x/sys/unix.Setattrlist golang.org/x/sys/unix.Setxattr golang.org/x/sys/unix.Splice golang.org/x/sys/unix.Symlink golang.org/x/sys/unix.Symlinkat golang.org/x/sys/unix.Tee
golang.org/x/sys/unix.Truncate golang.org/x/sys/unix.Undelete golang.org/x/sys/unix.Unlink golang.org/x/sys/unix.Unlinkat golang.org/x/sys/unix.Unmount golang.org/x/sys/unix.Utime golang.org/x/sys/unix.Utimes golang.org/x/sys/unix.UtimesNano
golang.org/x/sys/unix.UtimesNanoAt golang.org/x/sys/unix.Vmsplice golang.org/x/sys/unix.Write golang.org/x/sys/unix.Writev
golang.org/x/sys/unix.Acct golang.org/x/sys/unix.FcntlFstore golang.org/x/sys/unix.FcntlInt golang.org/x/sys/unix.FsconfigCreate golang.org/x/sys/unix.FsconfigReconfigure golang.org/x/sys/unix.FsconfigSetBinary golang.org/x/sys/unix.FsconfigSetFd golang.org/x/sys/unix.FsconfigSetFlag
golang.org/x/sys/unix.FsconfigSetPath golang.org/x/sys/unix.FsconfigSetPathEmpty golang.org/x/sys/unix.FsconfigSetString golang.org/x/sys/unix.Fsmount golang.org/x/sys/unix.Fsopen golang.org/x/sys/unix.Fspick golang.org/x/sys/unix.IoctlGetInt golang.org/x/sys/unix.IoctlGetTermios
golang.org/x/sys/unix.IoctlGetUint32 golang.org/x/sys/unix.IoctlGetUint64 golang.org/x/sys/unix.IoctlGetWinsize golang.org/x/sys/unix.IoctlIfreq golang.org/x/sys/unix.IoctlLoopConfigure golang.org/x/sys/unix.IoctlLoopSetStatus64 golang.org/x/sys/unix.IoctlRetInt golang.org/x/sys/unix.IoctlSetInt
golang.org/x/sys/unix.IoctlSetPointerInt golang.org/x/sys/unix.IoctlSetString golang.org/x/sys/unix.IoctlSetTermios golang.org/x/sys/unix.IoctlSetWinsize golang.org/x/sys/unix.Madvise
golang.org/x/sys/windows.Bind golang.org/x/sys/windows.Chmod golang.org/x/sys/windows.Chown golang.org/x/sys/windows.CreateDirectory golang.org/x/sys/windows.CreateFileMapping golang.org/x/sys/windows.CreateHardLink golang.org/x/sys/windows.CreateSymbolicLink
golang.org/x/sys/windows.DefineDosDevice golang.org/x/sys/windows.DeleteFile golang.org/x/sys/windows.DeleteVolumeMountPoint golang.org/x/sys/windows.DeviceIoControl golang.org/x/sys/windows.Fchmod golang.org/x/sys/windows.Fchown golang.org/x/sys/windows.Ftruncate
golang.org/x/sys/windows.Lchown golang.org/x/sys/windows.Link golang.org/x/sys/windows.MapViewOfFile golang.org/x/sys/windows.Mkdir golang.org/x/sys/windows.MoveFile golang.org/x/sys/windows.MoveFileEx golang.org/x/sys/windows.NtSetEaFile
golang.org/x/sys/windows.NtSetInformationFile golang.org/x/sys/windows.RemoveDirectory golang.org/x/sys/windows.Rename golang.org/x/sys/windows.Rmdir golang.org/x/sys/windows.SetEndOfFile golang.org/x/sys/windows.SetFileAttributes
golang.org/x/sys/windows.SetFileInformationByHandle golang.org/x/sys/windows.SetFileTime golang.org/x/sys/windows.SetFileValidData golang.org/x/sys/windows.SetKernelObjectSecurity golang.org/x/sys/windows.SetNamedSecurityInfo golang.org/x/sys/windows.SetSecurityInfo
golang.org/x/sys/windows.SetVolumeLabel golang.org/x/sys/windows.SetVolumeMountPoint golang.org/x/sys/windows.Symlink golang.org/x/sys/windows.Unlink golang.org/x/sys/windows.Utimes golang.org/x/sys/windows.UtimesNano golang.org/x/sys/windows.Write
golang.org/x/sys/windows.WriteFile
golang.org/x/sys/windows.CertOpenStore
github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateMkdir github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivatePostgresMkdir github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivatePostgresRename
github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateRemoveSameFile github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateRemove github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateRename
(*Cell).appendUpdateJournalEntry (*Cell).copyCheckpoint (*Cell).deleteDrillLocked (*Cell).discardJournalTail (*Cell).discardOwnCheckpoint (*Cell).finishRemoval (*Cell).journal (*Cell).journalCause (*Cell).listenRunServiceControl (*Cell).listenServiceControl (*Cell).preparePostgresDirectory
(*Cell).completeServiceLease (*Cell).publishServiceControlEndpoint (*Cell).publishServiceControlEndpointWithBoot (*Cell).publishServiceLease removeServiceEndpointFile (*Cell).reconcileOldBoot (*Cell).reconcileStartBoot (*Cell).removeCheckpointHeld (*Cell).removeOwnedServiceControlEndpoint (*Cell).removeServiceControlEndpoint (*Cell).stopChildOutcomeWithBudget (*Cell).sweepPostgresPending (*Cell).unsealCheckpointHeld
(*Cell).writePostgresConfig (*Cell).writeServiceDescriptor (*Cell).retireServiceTransition (*launchdAgentAdapter).inspectDirectories (*launchdAgentAdapter).removePlistIdentity (*systemdUserAdapter).inspectDirectories (*systemdUserAdapter).ownedUnit (*systemdUserAdapter).removeCreatedUnit acquireLock createWindowsTaskRecord
drillRootSweep makePrivateDir privateDir publishPrivateFile removePrivateFile writeAtomic writeAtomicBytes writeAtomicBytesOnce writeAtomicOnce writeAtomicRecord
(*Cell).bindServiceProcessBoot (*Cell).bindServiceProcessBootWithReader (*Cell).deleteCheckpointLocked (*Cell).inventoryCheckpoint (*Cell).launchChild (*Cell).launchWindows
(*Cell).logFile (*Cell).startChild (*Cell).startChildContext (*Cell).startChildPrepared (*Cell).stopChildOutcome (*Cell).terminateChild (*Cell).updateStep
(*Cell).waitReadyWithPortRecovery (*Cell).witnessCheckpoint (*Cell).writeUpdateRecord (*launchdAgentAdapter).cleanupPartial (*systemdUserAdapter).cleanupPartial InstallLocalShutdown
(*Cell).reserveAndCopyDrillLocked (*Cell).reserveAndCopyDrillOperation (*Cell).copyReservedDrillLocked (*Cell).reserveDrillLocked (*Cell).admitDrillCopy (*Cell).runDrillCopy
(*Cell).admitDrillTree (*Cell).admitDrillLaunchLocked (*Cell).admitDrillProcess drillPlatformProcessPath (*Cell).verifyClone (*Cell).drillSourceLockHeld (*Cell).drillSourceIntent (*Cell).drillMaintenanceAdmission (*Cell).drillSourceCold
(*Cell).publishDrillProcessRecord drillProduceArm drillProduceLaunch drillProduceStop
(*Cell).prepareDrillStartupLocked (*Cell).prepareDrillStartupWithSource (*Cell).publishDrillConfig (*Cell).stageDrillConfig (*drillPortGuard).release
drillSourceNameMatches drillSourcePortsValid drillReadStartup drillReadStartupFile drillStartupRefusal drillLaunchArgs
(*Cell).HoldUpdate (*Cell).HoldUpdateForStart (*Cell).holdUpdate
(*Cell).WithCommandUpdate (*Cell).WithStartingUpdate (*Cell).withUpdateStore (*updateCommandScope).checkCommandScope (*updateCommandScope).withCommandRead
(*updateCommandScope).proveCommandCandidate (*updateCommandScope).completeCommandSwitchRound (*updateCommandScope).checkCommandSwitchSource (*updateCommandScope).permitCommandSwitchRelease
(*Cell).readUpdateOpening (*updateCommandScope).normalizeCommandOpening (*updateCommandScope).settleCommandOpening updateOpeningObservation updateOpeningReceipts
(*updateCommandScope).readCommandPhysical (*updateCommandScope).observeCommandPhysical (updateStore).readUpdatePhysicalReserve
(*updateCommandScope).settleCommandUpdate (*updateCommandScope).finishCommandUpdate
(*updateCommandScope).forwardCommandUpdate (*updateCommandScope).finishCommandForward (*updateCommandScope).departCommandPostgres (*updateCommandScope).readCommandSelection updateForwardArm commandEvidence
(*updateCommandScope).appendCommandSwitchCommit (updateStore).checkUpdateColdBeforeSwitch
(*updateCommandScope).readCommandForwardRoom (*updateCommandScope).releaseCommandForwardRoom (updateStore).readUpdateForwardBudgetRoom (updateStore).inspectUpdateReserve updateForwardRoomDemand
(updateStore).persistUpdateForwardSQL (updateStore).recoverUpdateForwardPG
(*updateCommandScope).readCommandSwitch (updateStore).readCommandSwitchPreparation (updateStore).selectCommandSwitch commandSwitch judgeCommandSwitch updateSwitchLater
(*Cell).ReadUpdateStatus (*Cell).readUpdateStatusOnce (*Cell).readUpdateStatusRecords (*Cell).updateStatusServer updateStatusPhase
(*updateCommandScope).readCommandFinal (*updateCommandScope).readClosedUpdateDirection updateReadingRefusal
(updateStore).readPhysicalUpdateMoveTicket (updateStore).readUpdatePostgresStopState
(*updateCommandScope).decideCommandAbort (*updateCommandScope).backOutCommandAbort (*updateCommandScope).releaseCommandAbort (*updateCommandScope).withCommandAbortStep
(*startingUpdateHold).RevalidateInstallation (*startingUpdateHold).RevalidateHostSession (updateStore).checkStartingHold
(*github.com/witwave-ai/witself/internal/localcell/lockfile.Guard).RevalidateAt
WithUpdateOperation updateOperation
(*updateCommandScope).readCommandPrefix (*updateCommandScope).readCommandClaims (*updateCommandScope).readCommandVolume (*updateCommandScope).readCommandTargetVersions (*updateCommandScope).useCommandTarget (*updateCommandScope).keptTargetVersions
(*updateCommandScope).readUpdateSource (*updateCommandScope).admitUpdateCold (*updateCommandScope).readUpdateServiceArtifacts (*updateCommandScope).reapCommandPreparations
(*updateCommandScope).readCommandRoom (*updateCommandScope).estimateCommandPreparation (*updateCommandScope).prepareCommandUpdate (*updateCommandScope).openCommandUpdate (*updateCommandScope).withCommandEffect (*updateCommandScope).answerCommandEffect buildUpdatePreparation
(*updateCommandScope).keptCommandPreparation (*updateCommandScope).appendCommandEvent (*updateCommandScope).beginCommandUpdate (*updateCommandScope).quiesceCommandUpdate
(*updateCommandScope).writeCommandStageClaim (*updateCommandScope).issueCommandStageTicket (*updateCommandScope).settleCommandStageTicket
(*updateCommandScope).sweepCommandStageRecord (*updateCommandScope).consumeCommandStageClaim (*updateCommandScope).advanceCommandStageTicket
(*updateCommandScope).startCommandCopy (*updateCommandScope).checkCommandCopyRoom (*updateCommandScope).copyCommandCold (*updateCommandScope).checkCommandStageRoom (*updateCommandScope).checkCommandRoom (*updateCommandScope).readCommandCopyEvent
(*updateCommandScope).checkCommandSweptRoom (*updateCommandScope).finishCommandCopy (*updateCommandScope).checkCommandMigrationRoom (*updateCommandScope).recheckCommandSource
(*updateCommandScope).keptCommandCold (*updateCommandScope).measureCommandTarget (*updateCommandScope).startCommandCandidate (*updateCommandScope).closeCommandCandidate (*updateCommandScope).migrateCommandCandidate (*updateCommandScope).readCommandMigrationCopy
(*updateCommandScope).admitCommandCold (*updateCommandScope).recheckCommandCold
(*updateCommandScope).readUpdateRecoverySource (*updateCommandScope).measureUpdateBudget
(*updateCommandScope).approveUpdateBudget (*updateCommandScope).measureUpdateBudgetWith makeUpdateBudgetObservation (*updateRecordBudgetUse).add calculateUpdateBudgetShortage readUpdateBudgetVolumeRoom
(*updateCommandScope).checkUpdateWorkRoom (updateStore).readUpdateBudgetRoom (updateStore).readUpdateSettlementRoom
updateAdmissionIdentities (updateColdWitness).readUpdateAdmissionPG (updateStore).readUpdateAdmissionService readUpdateAdmissionDescriptor
renderUpdatePGConfig updatePGClientConfig updatePGStartRoles
(updateStore).underUpdateColdSource (updateStore).underUpdateTarget (updateStore).withUpdateTargetPostgres observeUpdateCapacityVolume
measureUpdateBudgetVolume measureUpdateCapacityTree walkUpdateCapacityTree measureUpdateCopy (*updateCopySession).setInventoryTemplate (*updateCopySession).makeDirectory (*updateCopySession).giveBack
updateReserveVolume updateReserveVolumeKind updateReserveVolumeUnit parseUpdateWALSegmentBytes
(*Cell).AdmitServiceRegistration (*Cell).updateLineAllows (*systemdUserAdapter).admitStartEffect
(*Cell).readUpdateStableOwner (*Cell).loadUpdateStableOwner openUpdateOwnerRecord
(*Cell).readUpdateBarrierBoot
newUpdateStore (updateStore).checkUpdateStore (updateStore).checkReadUpdateStore readUpdateStoreBytes readUpdateStoreFile readUpdateStoreFileLimited (updateStore).canInitializeUpdateCounter (*updateStore).spendUpdateGeneration
(updateStore).writeUpdateStoreRecord (updateStore).readUpdatePreparationSet (updateStore).observeUpdatePreparation (*updateStore).publishUpdatePreparation (updateStore).updatePreparationRecords
(updateStore).updatePreparationRecordBytes (updateStore).estimateUpdatePreparationRecordBytes (updatePlan).updatePlanBytes updatePlanOperationDigest updateCopyEstimateOperation updateBudgetFenceTime measureUpdateRecordBudget
updateDisposalRecordBytes updateMaintenanceBytes updateTerminalLine github.com/witwave-ai/witself/internal/localcell/servicebinding.Encode
(updateStore).recordUpdateAbort (updateStore).readUpdateDisposalProgress (updateStore).readUpdateDisposalRecords (updateStore).writeUpdateDisposalRecord (updateStore).syncUpdateDisposalRecord (updateStore).saveUpdatePrivateRecord readUpdateDisposalRecord
(updateStore).decideUpdateAbort (updateStore).settleUpdateAbortFacts updateAbortFor updateEvidenceObserver
(updateStore).backOutUpdate (updateStore).disposeUpdateAbortReserve
(*updateDisposalSession).readUpdateAbortDeparture
(updateStore).withUpdateDisposal (*updateDisposalSession).disposalHeld (*updateDisposalSession).disposalAbsent (*updateDisposalSession).syncDisposalRecord
(*updateDisposalSession).readUpdateDisposal (*updateDisposalSession).projectUpdateDisposal (*updateDisposalSession).publishUpdateDisposal (*updateDisposalSession).settleUpdateDisposal (*updateDisposalSession).checkDisposalDeparture (*updateDisposalSession).settleUpdateRemainder
readUpdateRemainderSocket readUpdatePGLeftover updateRemainderProfileMember
(*updateDisposalSession).disposalEffect (*updateDisposalSession).disposalSourceInPlace walkUpdateDisposal statUpdateDisposal
(*updateDisposalSession).proveDisposalSource (*updateDisposalSession).recheckDisposalSource
(*updateDisposalSession).observeUpdateRecoverySource (*updateDisposalSession).observeUpdateRecoveryBeforeCommit
(*updateDisposalSession).observeUpdateRecoveryCommitted (*updateDisposalSession).compareUpdateRecoveryWitness (*updateDisposalSession).observeUpdateRecoveryTicket
(updateColdSource).observeUpdateColdWithPrior (updateColdSource).observeUpdateDisposalSource
(updateColdSource).observeUpdateCold (updateColdObservation).syncUpdateCold (updateColdObservation).recheckUpdateCold (updateColdWitness).measureUpdatePGSource
(updateStore).writeUpdateStageClaim (updateStore).readUpdateStageClaims (updateStore).writeUpdateStageTicket (updateStore).advanceUpdateStageTicket
(updateStore).updateStageClaimPath (updateStore).readUpdateStageTickets (updateStore).ensureUpdateStageDir readUpdateStageNames (updateStore).readUpdateStageTemporary
(updateStore).readUpdateStageMembers updateStageObligations
(updateStore).updateStageWriteView (updateStore).removeUpdateStageRecord (updateStore).consumeUpdateStageClaim (updateStore).advanceUpdateStageRecords (updateStore).sweepUpdateStageTemporary
(updateStore).settleUpdateStageOpener (updateStore).settleUpdateStageTicket
(updateInstallationHold).RevalidateInstallation
(*Cell).readUpdateLog (*Cell).observeUpdateLog (*Cell).observeUpdateLogCleanup (*Cell).settleUpdateLog (*Cell).closeUpdateLog (*Cell).changeUpdateLog (*updateStore).openUpdateLog
(*Cell).settleUpdateJournalClosure
(*Cell).sameUpdateLogDirectory
(*Cell).observeUpdateProgress (*Cell).observeUpdateProgressPrefix (*Cell).settleUpdateProgress (updateStore).appendUpdateProgress (updateStore).ensureUpdateStoreRecord readUpdateProgressRecord (*Cell).updateProgressFenceAllows readUpdateTerminal
validateUpdateProgressProof updateTxnSwitchBinding
(updateStore).continueUpdateProgress (updateStore).readUpdateEventStart (updateStore).readUpdateEventSelection (updateStore).readUpdateEventLanding (updateStore).updateEventHeld updateEventLine newUpdateEventLine updateLandingPublicationReceipt
(updateColdSource).checkUpdateColdHolds (*Cell).observeUpdateStopped (*Cell).observeUpdateStoppedProcesses (*Cell).observeUpdateService
(updateStore).publishUpdateMaintenance (updateStore).acknowledgeUpdateMaintenance (updateStore).checkUpdateMaintenancePreparation (updateStore).settleUpdateStoreRecord
(*Cell).checkUpdateDerived (*Cell).readUpdateDerivedIntent (*Cell).updateRecordPath (*Cell).updateIntentPath (updateStore).writeUpdateDerived (updateStore).advanceUpdateTerminal
observeUpdatePermit readUpdatePermit readUpdatePermits (updateStore).beginUpdatePermit (updateStore).reapUpdatePermit (updateStore).checkUpdatePermitScope (updateStore).writeUpdatePermit
updatePermitNextNumber (updateStore).readUpdateFinalSQL updateSQLPrincipals
(updateStore).recoverUpdatePostgres (updateStore).removeUpdateProofRole
(updateStore).readUpdateAttempts (updateStore).readUpdateAttemptsWith (updateStore).checkUpdateAttemptPreparation updateAttemptExpectations
(updateStore).observeUpdateAttempts compareUpdateExitExpectations
(updateStore).updatePrivatePGOrigin (updateStore).updatePrivatePGLaunchedHere
(updateStore).checkUpdatePGDeparture (updatePGDeparture).recheckUpdatePGDeparture
(updatePGDeparture).readUpdatePGDeparture (updatePGDeparture).readUpdatePGDepartureProgress (updatePGDeparture).updatePGDepartureHeld
(updateLaunchedProcess).sendUpdateMigrationGrant (updateLaunchedProcess).waitUpdateNaturalExit (updateStore).observeUpdateMigrationExit
(updateStore).runUpdateMigrationAttempt (updateStore).checkHeldUpdateProgress (updateStore).checkHeldUpdatePrefix (updateStore).appendHeldUpdateEvent (*UpdateHold).takeUpdateMigrationTurn buildUpdateMigrationOrder (updateMigrationLine).receiveUpdateMigrationAnswer (updateMigrationLine).closeUpdateMigrationLine
(updateStore).runUpdateMigration (updateStore).proveUpdateMigrationDeparture (updateStore).waitUpdateMigrationSessions (updateStore).createUpdateProofRole (updateStore).withUpdateProofAdmin
(updateStore).withUpdateHealth (updateStore).exchangeUpdateHealth (updateStore).readUpdateHealthBinding (updateStore).readUpdateHealthProgress checkUpdateHealthEndpoint bindUpdateHealthProcesses checkUpdateHealthProcesses updateHealthProgress
newUpdateSwitchRound useUpdateSwitchRound
(updateStore).checkUpdateMigrationStart
compareUpdateMigrationExitLaunches updateMigrationExitExpectations validUpdateExitProofMode updateMigrationExitObservation updateProcessCompletion updateExitMigration updateExitObserve
(updateStore).departUpdatePostgres (updatePGDeparture).checkUpdatePGDepartureFinal (updatePGDeparture).readUpdatePGDepartureAttempts (updatePGDeparture).readUpdatePGDepartureFinal (updatePGDeparture).finishUpdatePGDeparture updateExitFinalCheck
(updateStore).proveUpdateRestrictedExit (updateStore).stopUpdatePostgres (updateStore).hardAbortUpdatePostgres (updateStore).checkUpdateSQLShutdown
updateTxnScan updateTxnSelect updateProcessHolds validUpdatePermitAttempt updatePGPermitRole isUpdatePGPermitRole
(*Cell).processSurvey (*processSurvey).updateNamespace (*processSurvey).runUpdatePass (*processSurvey).look (*processSurvey).isUpdatePostgres
updateExitOrder openUpdateExitProcess (updateStore).updateExitInertHelper classifyUpdateExit
openUpdateProcessLog runUpdateProcessHelper openUpdatePGDir updatePGStopEntry (*Cell).readUpdatePGControl
(*UpdateHold).check (*UpdateHold).RevalidatePair (*UpdateHold).PublicationUnproved (*UpdateHold).withdrawUpdatePublication (*Cell).updateFenceAbsent writeUpdateJournalLine writeUpdateJournalBytes
(updateStore).readUpdateReference (updateStore).currentUpdateReference (updateStore).readUpdateReapInventory (updateStore).readUpdateReapFolder (updateStore).reapUpdatePreparations (updateStore).removeUpdateReapMember (updateStore).removeUpdateCounterPending (updateStore).syncUpdateReapDirectory readUpdateHistoryNames
(updateStore).readUpdateEvidence (*Cell).observeUpdateEvidence (*Cell).collectUpdateEvidence
(*Cell).readUpdateEvidenceScope (*Cell).joinUpdateEvidence (*Cell).readUpdateIdleEvidence (*Cell).sameUpdateEvidenceLog
(updateStore).canInitializeUpdateJournalNames (*Cell).matchesUpdatePreparation decodeUpdateLocalRecord
(updateStore).createUpdateReserve (updateStore).readUpdateReserve (updateStore).shrinkUpdateReserve (updateStore).releaseUpdateReserve (updateStore).disposeUpdateReserve
(updateStore).withUpdateOperation (updateStore).withUpdateReserve (updateStore).useUpdateReserve (updateStore).clearUpdateReserve (*updateReserveSession).reserveEffect (*updateReserveSession).observeReserve
(*updateReserveSession).allocateReserveFile (*updateReserveSession).pinReserveFile (*updateReserveSession).removeReserveFile (*updateReserveSession).reserveFileBytes (*updateReserveSession).syncReserveWorking (*updateReserveSession).reserveNamed
openUpdateCapacityEntry publishUpdateReserveRecord publishUpdatePrivateRecord
github.com/witwave-ai/witself/internal/localcell/update.ValidSet github.com/witwave-ai/witself/internal/localcell/update.BindingCommitment github.com/witwave-ai/witself/internal/localcell/update.CustodyIdentifier github.com/witwave-ai/witself/internal/localcell/update.ReserveAllocation
github.com/witwave-ai/witself/internal/localcell/update.FundedRecoveryStarts
github.com/witwave-ai/witself/internal/localcell/update.CheckBudget github.com/witwave-ai/witself/internal/localcell/update.CheckpointSpace
github.com/witwave-ai/witself/internal/localcell/update.NextUpdateStep
github.com/witwave-ai/witself/internal/localcell/update.DecodeProgressEvidence github.com/witwave-ai/witself/internal/localcell/update.ProgressEvidence github.com/witwave-ai/witself/internal/localcell/update.ProgressEvidenceKind
github.com/witwave-ai/witself/internal/localcell/update.MeasureMigration github.com/witwave-ai/witself/internal/localcell/update.MigratedProgress github.com/witwave-ai/witself/internal/localcell/update.MigrationFirstAttemptDeparted
github.com/witwave-ai/witself/internal/localcell/update.ProgramsProgress github.com/witwave-ai/witself/internal/localcell/update.HealthProgress
github.com/witwave-ai/witself/internal/localcell/update.CommitProgress github.com/witwave-ai/witself/internal/localcell/update.LandedProgress github.com/witwave-ai/witself/internal/localcell/update.CopyProgress github.com/witwave-ai/witself/internal/localcell/update.ReadMoveTicket
github.com/witwave-ai/witself/internal/store.VerifySyncPrincipalCatalog
installerOwnerCatalogSQL installerMigratorCatalogSQL installerStartupGrantsSQL installerStartupAccessGrantSQL
(updateStore).copyUpdateCold (updateStore).readUpdateCopy (updateStore).withUpdateCopy (updateStore).withUpdateCopyReader (*updateCopySession).admitCopyEffects
(*updateCopySession).compareAdmittedCopyMembers (*updateCopySession).compareCopyMember (*updateCopySession).readCopyMember (*updateCopySession).withCopyMember
(*updateCopySession).readCopyInventory (*updateCopySession).compareCopyTree
(github.com/witwave-ai/witself/internal/localcell/update.StageTicket).SweepPlace
(updateStore).prepareUpdateMoveTicket (updateStore).prepareUpdateMoveTicketAt (updateStore).proveUpdateTicket (updateStore).proveUpdateTicketData readUpdateLandOldControl
(updateStore).checkExistingUpdateMoveTicket (updateStore).readUpdateTicketProgress (updateStore).readUpdateTargetVersions (updateStore).measureTargetVersions (*updateCopySession).readUpdateTicketInventory checkUpdateTicketProgress updateTicketSQLTargetMatches updateTicketWitnessMatches
(updateStore).settleUpdateCustody (*updateCopySession).settleUpdateCopyCustody (updateStore).removeUpdatePGSettings readUpdateCustody updateCustodyAbsent
(*Cell).verifyUpdateTicketCold
openUpdateLandDir openUpdateLandParents runUpdateLanding (updateStore).landUpdateData (updateStore).updateLandingScope (updateLanding).recheckUpdateLandTrees (updateLanding).observeUpdateLand
(updateStore).landUpdateOperation (*updateCommandScope).landedUpdateTicket (*updateDisposalSession).readUpdatePhysicalNames
(updateLanding).recheckUpdateLandParents
digestUpdateLandTree walkUpdateTree
publishUpdateRecordTemp
(updateStore).withUpdateLandingNames (updateStore).publishUpdateLandingRecord (updateStore).updateLandingReference clearUpdateReferenceTemps
(updateStore).publishUpdateManifest (updateStore).publishUpdateReference (updateStore).readUpdateLandingNames
`)

// packageReferencesList is every non-test file of the package, then its import
// paths on one "import" line, then each of its declarations that references a
// guarded object, with the count. The journal digest writes are included under
// (*os.File).Write because the inventory also checks matching interfaces.
var packageReferencesList = `
checkpoint.go
	import bytes context crypto/sha256 encoding/hex encoding/json errors github.com/witwave-ai/witself/internal/id github.com/witwave-ai/witself/internal/localcell/update github.com/witwave-ai/witself/internal/runtimeconfig io io/fs math os os/exec path path/filepath regexp runtime slices sort strings sync time unicode/utf16 unicode/utf8
	(*Cell).DeleteCheckpoint (*Cell).deleteCheckpointLocked
	(*Cell).admitCheckpoint openPostgresReader readRegular
	(*Cell).checkpointLocked (*Cell).copyCheckpoint (*Cell).inventoryCheckpoint (*Cell).journal (*Cell).witnessCheckpoint
	(*Cell).checkpointOps openPrivateReader x3
	(*Cell).closeCheckpointFailure (*Cell).journal
	(*Cell).closeCheckpointLeftover (*Cell).journal
	(*Cell).copyCheckpoint (*Cell).openCheckpointSource (*os.File).Write privateDir
	(*Cell).deleteCheckpointLocked (*Cell).journal privateDir
	(*Cell).inventoryCheckpoint openPrivateReader x2
	(*Cell).openCheckpointEntry openPrivateReader x2
	(*Cell).planCheckpoint path/filepath.WalkDir
	(*Cell).recoveryAbsent os.OpenRoot
	(*Cell).refuseBeforeLockNames acquireLock
	(*Cell).validateRecovery os.ReadDir privateDir
	(*Cell).witnessCheckpoint (*Cell).openCheckpointSource
	(*checkpointPlan).need github.com/witwave-ai/witself/internal/localcell/update.CheckpointSpace
	checkpointComplete openRegular
checkpoint_journal_binding_other.go
	import context os
checkpoint_journal_binding_unix.go
	import context errors golang.org/x/sys/unix io os path/filepath syscall
	(*Cell).journalBindings path/filepath.EvalSymlinks
	(*Cell).repairOwnedJournal (*os.Root).OpenRoot
	(*Cell).syncCheckpointJournalPrefix (*os.Root).OpenRoot os.OpenRoot
	openCheckpointJournalFile (*os.Root).OpenFile
checkpoint_journal_binding_windows.go
	import cmp context errors github.com/witwave-ai/witself/internal/runtimeconfig golang.org/x/sys/windows io os strings
	(*Cell).repairOwnedJournal (*os.Root).OpenRoot github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateHold x2 github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateHoldPath
	(*Cell).syncWindowsJournalPrefix github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateHold github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateHoldPath github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateNameIdentity github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateOpenFlush
	(*Cell).windowsJournalBound github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateNameIdentity
checkpoint_journal_repair.go
	import bytes context crypto/sha256 errors io os runtime
	(*Cell).RepairCheckpointJournal acquireLock os.OpenRoot
	(*Cell).settleCheckpointJournal (*os.File).Truncate
checkpoint_other.go
	import context os
checkpoint_root.go
	import errors os path/filepath runtime
	(*Cell).holdRecovery os.OpenRoot
	syncRootDirectory (*os.Root).Open
checkpoint_root_windows.go
	import errors io/fs os
	(*Cell).discardOwnCheckpoint (*Cell).holdCheckpoint (*Cell).removeCheckpointHeld (*os.Root).Remove
	(*Cell).holdCheckpoint (*Cell).holdRecovery (*os.Root).OpenRoot
	(*Cell).removeCheckpointHeld (*os.Root).Open (*os.Root).Remove (*os.Root).RemoveAll
	(*Cell).unsealCheckpointHeld (*os.Root).Remove
checkpoint_tree_other.go
	import context io/fs os
checkpoint_tree_unix.go
	import context errors golang.org/x/sys/unix io/fs os path path/filepath slices
	(*checkpointTree).hold (*Cell).holdRecovery
	(*checkpointTree).listing (*os.Root).Open
	(*checkpointTree).record (*os.File).Write
	(*checkpointTree).retain golang.org/x/sys/unix.FcntlInt
	(*checkpointTree).snapshot (*os.Root).Open
	(*checkpointTree).target (*os.Root).Open
	checkpointTreeRemoveDirectory golang.org/x/sys/unix.Unlinkat
checkpoint_tree_windows.go
	import context errors io/fs os path path/filepath
	(*checkpointTree).adopt (*Cell).holdCheckpoint
	(*checkpointTree).check path/filepath.WalkDir
	(*checkpointTree).createTemp createPrivateTemp
	(*checkpointTree).discard (*Cell).discardOwnCheckpoint
	(*checkpointTree).listing os.ReadDir
	(*checkpointTree).mkdir privateDir
	(*checkpointTree).open openPrivateReader
	(*checkpointTree).publish publishPrivateFile
	(*checkpointTree).record writeAtomicBytes
	(*checkpointTree).snapshot path/filepath.WalkDir
	(*checkpointTree).sweep (*Cell).removeCheckpointHeld
	(*checkpointTree).sync syncDirectory
	(*checkpointTree).target os.ReadDir privateDir
	(*checkpointTree).unseal (*Cell).unsealCheckpointHeld
checkpoint_unix.go
	import context os path/filepath reflect syscall
	(*Cell).openCheckpointSource (*os.Root).OpenFile os.OpenRoot
checkpoint_verify.go
	import bytes context crypto/sha256 encoding/hex encoding/json io io/fs math os path/filepath reflect strings time unicode/utf8
	checkpointVerifyRead openPrivateReader
	checkpointVerifyTree path/filepath.WalkDir
checkpoint_windows.go
	import context github.com/witwave-ai/witself/internal/runtimeconfig golang.org/x/sys/windows os path/filepath
	(*Cell).openCheckpointSource github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivatePostgresOpen
commands.go
	import bytes context crypto/rand encoding/base64 errors fmt io net net/http os os/exec path/filepath regexp runtime strconv strings time
	(*Cell).configurePostgres (*Cell).sweepPostgresPending (*Cell).writePostgresConfig
	(*Cell).logFile openRegularWriter
	(*Cell).makePassword writeAtomicBytes
	(*Cell).password openPrivateReader readRegular
	(*Cell).pgCommand (*Cell).logFile (*os.File).Write x2
	(*Cell).startChild (*Cell).startChildContext
	(*Cell).startChildContext (*Cell).startChildPrepared
	(*Cell).startChildPrepared (*Cell).bindServiceProcessBoot (*Cell).launchChild (*Cell).logFile
	ready (*net.UnixListener).Close
doc.go
drill_config.go
	import fmt path/filepath strconv strings
drill_config_admission.go
	import context crypto/sha256 encoding/hex io os slices strings
	(*Cell).admitDrillLaunchLocked (*Cell).admitDrillTree (*Cell).drillSourceCold (*Cell).drillSourceIntent (*Cell).drillSourceLockHeld (*Cell).verifyClone drillReadStartup drillSourcePortsValid x2 drillStartupRefusal x3
	(*Cell).drillSourceCold drillSourceNameMatches drillStartupRefusal x4 os.ReadDir
	(*Cell).drillSourceIntent (*Cell).drillMaintenanceAdmission drillSourceNameMatches x3 drillStartupRefusal x10 os.ReadDir x2 privateDir x2
	drillReadStartup drillReadStartupFile drillStartupRefusal x2
	drillReadStartupFile drillStartupRefusal x6
drill_config_publish.go
	import context crypto/rand encoding/base32 io net os path/filepath runtime slices
	(*drillStartupHandoff).close (*drillPortGuard).release
	(*Cell).checkDrillProfileRecord drillStartupRefusal x2
	(*Cell).prepareDrillStartupLocked (*Cell).prepareDrillStartupWithSource
	(*Cell).prepareDrillStartupWithSource (*Cell).admitDrillLaunchLocked (*Cell).publishDrillConfig drillLaunchArgs drillStartupRefusal x4
	(*Cell).publishDrillConfig (*Cell).stageDrillConfig x3 (*os.Root).Open x2 (*os.Root).Rename drillStartupRefusal x11
	(*Cell).stageDrillConfig (*os.File).Write drillStartupRefusal x8
	drillConfigWrite (*os.File).Write
drill_copy.go
	import context crypto/sha256 encoding/hex io os slices strings
	(*Cell).runDrillCopy (*Cell).verifyClone
	drillCopyTransfer (*os.File).Write (*os.File).WriteAt
drill_copy_admission.go
	import context crypto/sha256 encoding/hex errors io os path slices strings
	(*Cell).admitDrillCopy (*Cell).admitDrillTree
	(*Cell).openDrillCopyRecovery (*os.Root).Open os.OpenRoot
	drillCopyNamedReader openPrivateReader
drill_copy_linux.go
	import context golang.org/x/sys/unix os syscall
	drillCopyOpen golang.org/x/sys/unix.Openat x2 os.NewFile x2
drill_copy_other.go
	import context os
drill_copy_record.go
	import context encoding/json errors os
	(*Cell).publishDrillCopyRecord (*os.File).Write (*os.Root).Open (*os.Root).Rename
drill_copy_sequence.go
	import context
	(*Cell).copyReservedDrillLocked (*Cell).admitDrillCopy (*Cell).runDrillCopy
	(*Cell).reserveAndCopyDrillLocked (*Cell).reserveAndCopyDrillOperation
	(*Cell).reserveAndCopyDrillOperation (*Cell).copyReservedDrillLocked (*Cell).reserveDrillLocked
drill_copy_windows.go
	import context github.com/witwave-ai/witself/internal/runtimeconfig golang.org/x/sys/windows os
	drillCopyOpen github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateBeneathWriter
drill_ports.go
	import context net net/netip
	(*drillPortGuard).release (*net.UnixListener).Close
	allocateDrillPort (*drillPortGuard).release x2 drillStartupRefusal x5
	listenDrillCandidate (*net.ListenConfig).Listen
drill_record.go
	import bytes encoding/json errors io strings
drill_process_admission.go
	import context os path/filepath runtime slices strings
	(*Cell).admitDrillProcess (*Cell).drillSourceCold (*Cell).drillSourceIntent (*Cell).drillSourceLockHeld (*Cell).verifyClone (*drillPortGuard).release x2 drillLaunchArgs drillPlatformProcessPath drillStartupRefusal x10
	(*drillProcessPlan).close (*drillPortGuard).release
drill_process_log.go
	import context errors io os sync
	(*drillProcessStreams).drain (*os.File).Write
drill_process_record.go
	import context encoding/json
	(*Cell).publishDrillProcessRecord (*os.File).Write (*os.Root).Open (*os.Root).Rename drillProduceArm drillProduceLaunch drillProduceStop
drill_process_paths_linux.go
	import context golang.org/x/sys/unix os path/filepath strings
	drillPlatformProcessPath golang.org/x/sys/unix.Open golang.org/x/sys/unix.Openat os.NewFile
drill_process_paths_other.go
	import context os
drill_process_paths_windows.go
	import context github.com/witwave-ai/witself/internal/runtimeconfig golang.org/x/sys/windows os path/filepath strings
	drillPlatformProcessPath github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateHoldPath
drill_reserve.go
	import context encoding/json errors github.com/witwave-ai/witself/internal/id io/fs os path path/filepath runtime strings
	(*Cell).drillReserveRecord (*os.File).Write (*os.Root).Remove (*os.Root).Rename
	(*Cell).reserveDrillLocked (*Cell).deleteDrillLocked (*os.Root).Open x5 os.OpenRoot
	drillReserveRoot (*os.Root).OpenRoot
drill_reserve_linux.go
	import errors golang.org/x/sys/unix math os runtime strings unsafe
	drillPlatformAllocate golang.org/x/sys/unix.Fallocate
	drillPlatformAt (*os.Root).Open golang.org/x/sys/unix.Openat
	drillPlatformCreate golang.org/x/sys/unix.Openat os.NewFile
	drillPlatformMap golang.org/x/sys/unix.Syscall unsafe.Pointer
	drillPlatformMkdir golang.org/x/sys/unix.Mkdirat
	drillPlatformOpen golang.org/x/sys/unix.Openat os.NewFile
	updateReserveVolume updateReserveVolumeKind updateReserveVolumeUnit
	updateReserveVolumeUnit golang.org/x/sys/unix.IoctlGetUint32
drill_reserve_other.go
	import os
drill_reserve_windows.go
	import errors github.com/witwave-ai/witself/internal/runtimeconfig golang.org/x/sys/windows math os strings unsafe
	drillPlatformAllocate golang.org/x/sys/windows.Ftruncate
	drillPlatformVerify unsafe.Pointer
drill_root.go
	import context errors io os path/filepath runtime strings syscall
	(*Cell).deleteDrillLocked (*os.Root).Open x2 (*os.Root).OpenRoot (*os.Root).Remove x2 drillRootSweep x2 os.OpenRoot
	(*Cell).drillRootList os.ReadDir
	drillRootClassify openPrivateFile os.ReadDir privateDir
	drillRootHeld (*os.Root).OpenFile
	drillRootNames (*os.Root).Open
	drillRootSweep (*os.Root).RemoveAll
	drillRootSync (*os.Root).Open
drill_storage.go
	import context errors math os strings
	(*Cell).admitDrillStorageLocked (*os.Root).Open os.OpenRoot
drill_storage_darwin.go
	import golang.org/x/sys/unix os
drill_storage_linux.go
	import golang.org/x/sys/unix os
drill_storage_other.go
	import os
drill_storage_windows.go
	import golang.org/x/sys/windows os unsafe
	drillPlatformVolume (*golang.org/x/sys/windows.LazyDLL).NewProc (*golang.org/x/sys/windows.LazyProc).Call x2 golang.org/x/sys/windows.NewLazySystemDLL unsafe.Pointer x4
environment_unix.go
environment_windows.go
	import errors golang.org/x/sys/windows path/filepath strings
files.go
	import bufio bytes context encoding/json errors fmt github.com/witwave-ai/witself/internal/runtimeconfig hash io os path/filepath runtime strings time
	(*Cell).discardJournalTail (*os.File).Truncate openRegularWriter
	(*Cell).journal (*Cell).journalCause
	(*Cell).journalCause (*os.File).Write openRegularWriter syncDirectory x2
	(*Cell).layout privateDir
	(*Cell).readJournal openRegular
	(*Cell).step (*Cell).journal x3 (*Cell).journalCause x2
	(*Cell).validateRoot path/filepath.EvalSymlinks privateDir x2
	openRegular openPrivateReader openRegularBy
	openRegularWriter openPrivateWriter
	parseJournalFile (*os.File).Write
	privateDir makePrivateDir syncDirectory
	readJSON openRegular
	readManifest readJSON readManifestBy
	readRegular openRegularBy
	syncDirectory os.Open
	syncJournalDirectory syncDirectory
	syncPrivateDirParent syncDirectory
	writeAtomic writeAtomicOnce
	writeAtomicBytes writeAtomicBytesOnce
	writeAtomicBytesOnce writeAtomicRecord
	writeAtomicRecord (*os.File).Write createPrivateTemp publishPrivateFile removePrivateFile syncDirectory x3 @linux syncDirectory @darwin,freebsd,solaris,windows
	writeAtomicOnce writeAtomicBytesOnce
files_other.go
	import context errors os runtime syscall time
	(*Cell).validatePostgresDirectory privateDir
	(*Cell).writePostgresConfig writeAtomicBytes
	createPrivateTemp os.CreateTemp
	makePrivateDir os.Mkdir
	openAdmissionRecord openServiceRecord
	openPlainReader openPrivateReader
	openPostgresReader openPrivateReader
	openPrivateFile os.OpenFile
	openPrivateReader os.OpenFile
	openPrivateWriter os.OpenFile
	publishPrivateFile os.Rename
	readManifestJSON readJSON
	readPostgresFile readPrivateFile
	readPrivateFile os.ReadFile
	readServiceRecordJSON readJSON
	removePrivateFile os.Remove
	removeServiceEndpointFile removePrivateFile
files_windows.go
	import context errors github.com/witwave-ai/witself/internal/runtimeconfig io os path/filepath
	createPrivateTemp github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateCreateTemp
	makePrivateDir github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateMkdir
	openAdmissionRecord openWindowsServiceSnapshot
	openPlainReader os.Open
	openPrivateFile github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateOpenFile
	openPrivateReader openPrivateFile
	openPrivateWriter openPrivateFile
	openWindowsServiceSnapshot github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateOpenSnapshot github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateValidateSnapshot
	publishPrivateFile github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateRename
	readManifestJSON github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateOpenSnapshot openRegularBy
	readPrivateFile openPrivateFile
	readServiceRecordJSON openWindowsServiceSnapshot
	removePrivateFile github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateRemove
	removeServiceEndpointFile github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateRemoveSameFile
	validatePrivateTree github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateValidateSnapshot path/filepath.WalkDir
fixed_cause.go
installation_identity.go
	import github.com/witwave-ai/witself/internal/id strings
installer_principal_credentials.go
	import context crypto/rand encoding/base64 errors github.com/witwave-ai/witself/internal/store io os reflect runtime strings
	(*Cell).credentialPassword openPrivateReader privateDir
	(*Cell).makePrincipalPasswords os.ReadDir privateDir x3 writeAtomicBytes
	(*Cell).validatePrincipalPasswords os.ReadDir privateDir
	openPrincipalCredentialFile openPrivateReader
installer_principals.go
	import context github.com/jackc/pgx/v5 github.com/jackc/pgx/v5/pgconn github.com/witwave-ai/witself/internal/runtimeconfig github.com/witwave-ai/witself/internal/store io slices strings time
	(*Cell).grantInstallerStartupAccess installerStartupAccessGrantSQL
	(*Cell).prepareSelectedHealthCredential privateDir
	validateInstallerCatalog installerMigratorCatalogSQL installerOwnerCatalogSQL
	verifyInstallerStartupGrants installerStartupGrantsSQL
launch_unix.go
	import context errors io os os/exec syscall
	(*Cell).launchChild (*net.UnixListener).Close (*os.File).Write x3 writeAtomic
	DispatchProcessHelper syscall.Exec
launch_windows.go
	import context errors golang.org/x/sys/windows os path/filepath runtime slices strings unicode/utf16 unsafe
	(*Cell).launchChild (*Cell).launchWindows
	(*Cell).launchWindows os.Open unsafe.Pointer x4 writeAtomic x3
initdb_other.go
	import os/exec
initdb_unix.go
	import errors os os/exec syscall time
	(*Cell).prepareInitDB syscall.Kill x3
lifecycle.go
	import context errors fmt os path/filepath runtime strconv time
	(*Cell).Inspect (*Cell).observePostmaster acquireLock
	(*Cell).Install (*Cell).journal (*Cell).preparePostgresDirectory installPostgresSyncForTest os.ReadDir x2 syncDirectory writeAtomic x2
	(*Cell).Remove (*Cell).finishRemoval x2 (*Cell).journal os.RemoveAll x2 writeAtomic x2
	(*Cell).Repair (*Cell).discardJournalTail (*Cell).finishRemoval (*Cell).journal writeAtomic
	(*Cell).Start (*Cell).bindServiceProcessBoot (*Cell).startChildPrepared x3 (*Cell).waitReadyWithPortRecovery x2
	(*Cell).begin (*Cell).journal
	(*Cell).finish (*Cell).journal writeAtomic
	(*Cell).finishRemoval os.Remove os.RemoveAll syncDirectory
	(*Cell).own acquireLock
	(*Cell).ownExisting acquireLock
	(*Cell).observePostmaster openPostgresReader readRegular
	(*Cell).postmaster (*Cell).observePostmaster
	(*Cell).principalStartOperations (*Cell).startChildPrepared x2 (*Cell).waitReadyWithPortRecovery x2
	(*Cell).processStateWithRecord readJSON
	(*Cell).recoverPostgresRecord (*Cell).postmaster openPostgresReader readRegular writeAtomic
	(*Cell).stopSelected (*Cell).stopChildOutcome
	(*Cell).stopSelectedLegacy (*Cell).terminateChild
	(*Cell).verifyAll (*Cell).postmaster
	(*Cell).verifyStartAccount writeAtomic
lock.go
	import context errors fmt os path/filepath
	acquireLock makePrivateDir openLockFile x2
lock_contention.go
	import context errors os path/filepath runtime
	classifyOwnershipFailure openLockFile
lock_unix.go
	import context errors os syscall
	openLockFile os.NewFile syscall.Open
lock_unsupported.go
	import context errors os
lock_windows.go
	import context errors golang.org/x/sys/windows os
	openLockFile openPrivateFile
port_recovery.go
	import context errors time
	(*Cell).waitReadyWithPortRecovery (*Cell).journalCause (*Cell).startChildContext
ports.go
	import context net
	(*Cell).prepareComponentPortsFor (*Cell).journalCause writeAtomic
	allocatePorts (*net.UnixListener).Close net.Listen
	probePorts (*net.UnixListener).Close net.Listen
postgres_files_windows.go
	import context errors github.com/witwave-ai/witself/internal/runtimeconfig os path/filepath
	(*Cell).preparePostgresDirectory github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivatePostgresMkdir
	(*Cell).writePostgresConfig (*os.File).Write github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivateCreateTemp github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivatePostgresRename removePrivateFile
	openPostgresReader github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivatePostgresOpen
	readPostgresFile github.com/witwave-ai/witself/internal/runtimeconfig.WindowsPrivatePostgresRead
postgres_pending.go
	import os path/filepath
	(*Cell).sweepPostgresPending os.ReadDir x3 removePrivateFile x3
postgres_token_other.go
	import os/exec
postgres_token_windows.go
	import errors golang.org/x/sys/windows os/exec path/filepath runtime strings syscall unsafe
	createRestrictedTokenProc (*golang.org/x/sys/windows.LazyDLL).NewProc golang.org/x/sys/windows.NewLazySystemDLL
	windowsPostgresToken (*golang.org/x/sys/windows.LazyProc).Call unsafe.Pointer x4
postgres_unix.go
	import context errors strconv strings
	(*Cell).startPostgres (*Cell).postmaster writeAtomic
postgres_windows.go
	import bytes context errors os path/filepath strconv strings time
	(*Cell).pendingPostgresWithoutPID readJSON
	(*Cell).pendingPostmasterPID readJSON
	(*Cell).startPostgres (*Cell).launchWindows (*Cell).logFile
	(*Cell).windowsPostgresReady readPostgresFile
	(*Cell).windowsStalePostmaster readPostgresFile
private_beneath_unix.go
	import errors golang.org/x/sys/unix io io/fs math/rand/v2 os strconv strings time
	privateBeneathAt (*os.Root).Open golang.org/x/sys/unix.Openat
	privateBeneathCreateTemp golang.org/x/sys/unix.Openat os.NewFile
	privateBeneathDup golang.org/x/sys/unix.FcntlInt os.NewFile
	privateBeneathMkdir golang.org/x/sys/unix.Mkdirat
	privateBeneathOpen golang.org/x/sys/unix.Openat os.NewFile
	privateBeneathOpened golang.org/x/sys/unix.Openat
	privateBeneathPublish golang.org/x/sys/unix.Renameat
	privateBeneathRemove golang.org/x/sys/unix.Unlinkat x2
	privateBeneathRemoveBelow golang.org/x/sys/unix.Unlinkat x2
	privateBeneathReplace golang.org/x/sys/unix.Renameat
private_tree_boundary.go
	import io/fs path/filepath strings
private_tree_snapshot.go
	import errors io/fs os path/filepath
process.go
process_census_linux.go
	import bytes context errors io os path/filepath slices strconv strings syscall
	(*Cell).processCensus (*Cell).processSurvey
	(*processSurvey).excludeFamily (*processSurvey).look
	(*processSurvey).pass (*processSurvey).isUpdatePostgres (*processSurvey).look
	(*processSurvey).runUpdatePass (*processSurvey).updateNamespace
	(processCensusProc).processes os.ReadDir
	(processCensusProc).read os.Open
process_darwin.go
	import errors fmt golang.org/x/sys/unix time
	processIdentity golang.org/x/sys/unix.Kill
process_linux.go
	import encoding/binary errors os strconv strings syscall time
	linuxProcessStartTicks os.ReadFile
	processIdentity os.ReadFile
	processStartedAt os.ReadFile x2
process_unix.go
	import errors os os/exec syscall
	signalTerminate syscall.Kill
process_unsupported.go
	import errors os os/exec time
process_windows.go
	import errors fmt golang.org/x/sys/windows os os/exec path/filepath syscall time
	windowsValidateProcessExecutable golang.org/x/sys/windows.CreateFile
readiness.go
	import context errors fmt io os strings time
	(*Cell).lastValueFreeDiagnostic openPrivateReader
reinstall.go
	import context errors fmt github.com/witwave-ai/witself/internal/store os path/filepath strconv strings
	(*Cell).finishReinstall (*Cell).journal writeAtomic
	(*Cell).reinstallAvailable openPostgresReader readRegular
	(*Cell).reinstallLocked writeAtomic
	(*Cell).startRetainedPostgres (*Cell).bindServiceProcessBoot
removal_hold.go
	import context errors os strconv strings
	(*Cell).ReconcileRemovalBoot (*Cell).RemovalAllows (*Cell).reconcileOldBoot acquireLock
	(*Cell).HoldForRemoval acquireLock
	(*Cell).StopInterruptedInstall (*Cell).RemovalAllows acquireLock openPostgresReader readRegular removePrivateFile
	(*Cell).proveStopped (*Cell).postmaster readJSON
removal_retention.go
	import context errors os time
	(*Cell).finishRetainedRemoval (*Cell).journal x3 openRegularWriter syncDirectory writeAtomic x2
	(*Cell).retainRemoval writeAtomic
rollback_policy.go
service.go
	import context errors
service_adapter_admission.go
	import context errors os path/filepath reflect runtime strings time
	serviceAdapterCanonicalPath path/filepath.EvalSymlinks
	serviceAdapterExistingLocks acquireLock
	serviceAdapterRemovalHostLock openLockFile
service_boot.go
	import context errors os runtime strings
	(*Cell).bindServiceProcessBoot (*Cell).bindServiceProcessBootWithReader
	(*Cell).bindServiceProcessBootWithReader readJSON writeAtomic
	(*Cell).checkOldPostmaster openPostgresReader readRegular
	(*Cell).reconcileOldBoot (*Cell).checkOldPostmaster (*Cell).postmaster readJSON removePrivateFile x2 syncDirectory x2
	(*Cell).reconcileServiceBootLocked (*Cell).reconcileStartBoot (*Cell).updateLineAllows readJSON writeAtomic
	(*Cell).reconcileStartBoot (*Cell).postmaster (*Cell).reconcileOldBoot readJSON removePrivateFile x2 syncDirectory x2
	(*Cell).startServicePostgres (*Cell).bindServiceProcessBoot
service_boot_darwin.go
	import errors fmt golang.org/x/sys/unix
service_boot_linux.go
	import errors os strings
	serviceBootID os.ReadFile
service_boot_unsupported.go
service_boot_windows.go
	import encoding/binary errors fmt golang.org/x/sys/windows runtime unsafe
	queryWindowsBootEnvironment (*golang.org/x/sys/windows.LazyProc).Call unsafe.Pointer x2
	windowsNtQuerySystemInformation (*golang.org/x/sys/windows.LazyDLL).NewProc golang.org/x/sys/windows.NewLazySystemDLL
service_control.go
	import context crypto/subtle encoding/json errors fmt io net net/http os runtime strconv sync time
	(*Cell).Control (*net.UnixListener).Close
	(*Cell).readServiceControlSecret openAdmissionRecord
	(*Cell).serveServiceControlForPlatform (*Cell).listenRunServiceControl (*Cell).removeServiceControlEndpoint (*os.File).Write x3
	startServiceControlServer (*os.File).Write
	writeServiceControlResponse (*os.File).Write
service_control_endpoint.go
	import context crypto/rand encoding/base32 encoding/json io os reflect strings
	(*Cell).completeServiceLease (*Cell).publishServiceLease readServiceRecordJSON
	(*Cell).publishServiceControlEndpoint (*Cell).publishServiceControlEndpointWithBoot
	(*Cell).publishServiceControlEndpointWithBoot readServiceRecordJSON writeAtomic
	(*Cell).readServiceControlEndpointRecord openServiceRecord
	(*Cell).readServiceControlEndpointRecordBy privateDir
	(*Cell).readServiceControlEndpointWithBoot openAdmissionRecord readServiceRecordJSON
	(*Cell).removeOwnedServiceControlEndpointBy openServiceRecord privateDir removeServiceEndpointFile
service_control_exit.go
	import bytes context crypto/rand encoding/base32 encoding/json errors fmt io net net/http os runtime strconv strings sync syscall time
	(*Cell).exitServiceHostForRemoval (*Cell).RemovalAllows x2 (*Cell).postmaster readJSON
	(*Cell).serveHostExit (*os.File).Write x2
	(*Cell).serviceHostExitIdentity readServiceRecordJSON
	(*Cell).serviceHostLeaseHeld openLockFile
	(*Cell).startHostExitRequest (*net.UnixListener).Close
	(*Cell).waitServiceHostExit readJSON readServiceRecordJSON
	(*serviceHostExitSession).finish (*net.UnixListener).Close
	(*supervisor).finishHostExit (*os.File).Write
service_control_exit_budget.go
	import context time
service_control_exit_unix.go
	import context net
service_control_exit_windows.go
	import context golang.org/x/sys/windows net
service_control_host_other.go
	import context net
	(*Cell).listenRunServiceControl (*Cell).listenServiceControl
service_control_unix.go
	import context errors net os syscall
	(*Cell).dialServiceControl (*net.Dialer).DialContext
	(*Cell).listenServiceControl (*net.UnixListener).Close x2 (*net.UnixListener).SetUnlinkOnClose net.ListenUnix os.Chmod removePrivateFile x2
	(*Cell).removeServiceControlEndpoint removePrivateFile
service_control_unsupported.go
	import context net
service_control_windows.go
	import context errors fmt golang.org/x/sys/windows io net os runtime sync time unsafe
	(*Cell).listenRunServiceControl (*Cell).completeServiceLease (*Cell).publishServiceControlEndpoint
	(*Cell).removeServiceControlEndpoint (*Cell).removeOwnedServiceControlEndpoint (*net.UnixListener).Close
	(*windowsPipeConn).io golang.org/x/sys/windows.WriteFile
	(*windowsPipeListener).Accept (*net.UnixListener).Close
	(*windowsPipeListener).acceptInstance (*os.File).Write x3
	windowsCreateNamedPipe golang.org/x/sys/windows.CreateNamedPipe
	windowsDialPipe golang.org/x/sys/windows.CreateFile
	windowsListenPipe golang.org/x/sys/windows.CreateNamedPipe
	windowsPipeValidateDescriptor unsafe.Pointer
service_binding.go
	import context errors github.com/witwave-ai/witself/internal/localcell/servicebinding io os
	(*Cell).AdmitServicePreparation (*Cell).updateLineAllows
	(*Cell).readServiceBinding openRegularBy
service_descriptor.go
	import context crypto/rand encoding/base64 errors io os os/user path/filepath reflect runtime strconv strings
	(*Cell).PrepareService (*Cell).updateLineAllows (*Cell).writeServiceDescriptor privateDir writeAtomicBytes
	(*Cell).RepairService (*Cell).RemovalAllows (*Cell).writeServiceDescriptor
	(*Cell).commitServiceFault (*Cell).writeServiceDescriptor
	(*Cell).readServiceDescriptorForOwner privateDir readManifestBy readManifestJSON readServiceRecordJSON
	(*Cell).serviceControlSecret openServiceRecord
	(*Cell).serviceControlSecretBy privateDir
	(*Cell).setServiceDesiredStateLocked (*Cell).updateLineAllows (*Cell).writeServiceDescriptor
	(*Cell).setServiceDesiredStateForRemoval (*Cell).RemovalAllows
	(*Cell).writeServiceDescriptor removePrivateFile syncDirectory writeAtomic x2
	openServiceRecord openPrivateReader openRegularBy
	validateServiceHost path/filepath.EvalSymlinks x2
service_directory.go
	import errors fmt
service_failure_site.go
	import errors fmt io sync/atomic
service_foreground.go
	import context errors os runtime
	(*Cell).acquireServiceLeaseForPlatform openLockFile privateDir
	(*Cell).recordServiceLease (*Cell).publishServiceLease
	(*heldServiceLease).admit openPrivateReader
service_health.go
	import context crypto/rand encoding/base64 encoding/json errors github.com/witwave-ai/witself/internal/runtimeconfig github.com/witwave-ai/witself/internal/store io maps net/http os time
	(*Cell).serviceAPICredential readJSON writeAtomic
	serviceAuthenticatedProbe (*net.UnixListener).Close
service_launchd.go
	import bytes context encoding/xml errors fmt io os os/exec path/filepath reflect slices strings time unicode unicode/utf8
	(*launchdAgentAdapter).Apply (*launchdAgentAdapter).cleanupPartial (*launchdAgentAdapter).inspectDirectories (*launchdAgentAdapter).removePlistIdentity (*os.File).Chmod (*os.File).Write os.OpenFile
	(*launchdAgentAdapter).Remove (*launchdAgentAdapter).removePlistIdentity
	(*launchdAgentAdapter).capability (*launchdAgentAdapter).inspectDirectories
	(*launchdAgentAdapter).cleanupPartial (*launchdAgentAdapter).removePlistIdentity
	(*launchdAgentAdapter).inspectDirectories os.Mkdir
	(*launchdAgentAdapter).ownedPlist (*launchdAgentAdapter).inspectDirectories openPlainReader
	(*launchdAgentAdapter).removePlistIdentity (*launchdAgentAdapter).inspectDirectories os.Remove
	(*launchdAgentAdapter).sync syncDirectory
service_launchd_darwin.go
	import context golang.org/x/sys/unix os os/exec os/user path/filepath strconv syscall time
service_lease_publish.go
	import fmt github.com/witwave-ai/witself/internal/runtimeconfig io os time
	(*Cell).publishServiceLease (*os.File).Write writeAtomicOnce
	(leasePublishHooks).defaults writeAtomicOnce x3
service_maintenance.go
	import context errors slices
service_repair.go
	import context errors os
	(*Cell).readSupervisorRecord readJSON
service_repair_linux.go
	import context errors github.com/witwave-ai/witself/internal/localcell/lockfile os reflect time
	(*Cell).clearServiceFault (*Cell).writeServiceDescriptor
	(*Cell).holdExistingLocks acquireLock
	(*Cell).readFaultRecord readJSON
	(*Cell).readFaultRecords privateDir
	(*Cell).readRepairState (*Cell).postmaster privateDir readJSON x2
	(*Cell).retireServiceTransition removePrivateFile syncDirectory
	(*faultRepair).decide (*Cell).retireServiceTransition
	(*faultRepair).recover (*Cell).discardJournalTail (*Cell).journal writeAtomic
	(*faultRepair).settle privateDir
	(*faultRepair).stopPrograms (*Cell).checkOldPostmaster (*Cell).postmaster
service_shutdown.go
	import context errors fmt runtime time
service_shutdown_descriptor.go
	import context crypto/rand crypto/subtle encoding/base64 encoding/json errors io path/filepath strings
service_shutdown_other.go
	import context github.com/witwave-ai/witself/internal/runtimeconfig time
	(*Cell).stopChildOutcome (*Cell).terminateChild
service_shutdown_policy.go
	import context errors time
service_shutdown_protocol.go
	import bufio bytes context encoding/json io sync
service_shutdown_supervisor.go
	import context errors
service_shutdown_windows.go
	import context encoding/json errors fmt github.com/witwave-ai/witself/internal/runtimeconfig golang.org/x/sys/windows os path/filepath strings sync time
	(*Cell).prepareShutdownLaunch privateDir
	(*Cell).stopChildOutcome (*Cell).stopChildOutcomeWithBudget
	(*Cell).stopChildOutcomeWithBudget readJSON removePrivateFile
	(*windowsShutdownChannel).serve (*net.UnixListener).Close
	InstallLocalShutdown writeAtomic
	readShutdownDescriptor openPrivateFile privateDir x3
	waitShutdownReady readJSON
	windowsShutdownRequest (*net.UnixListener).Close
service_supervisor.go
	import context errors fmt os runtime slices sync/atomic time
	(*Cell).Run (*os.File).Write x2
	(*supervisor).call (*os.File).Write
	(*supervisor).load readJSON
	(*supervisor).rememberProcesses readJSON x2
	(*supervisor).save writeAtomic
	(*supervisor).serveCommand (*os.File).Write
service_systemd.go
	import context path/filepath strconv strings unicode
service_systemd_adapter.go
	import bytes context encoding/json errors fmt io os path/filepath reflect strings syscall time
	(*systemdUserAdapter).Apply (*Cell).updateLineAllows (*os.File).Write (*systemdUserAdapter).admitStartEffect x6 (*systemdUserAdapter).cleanupPartial (*systemdUserAdapter).inspectDirectories (*systemdUserAdapter).ownedUnit (*systemdUserAdapter).removeCreatedUnit x3 os.Link os.OpenFile os.Remove x2
	(*systemdUserAdapter).Inspect (*systemdUserAdapter).ownedUnit
	(*systemdUserAdapter).Remove (*Cell).RemovalAllows (*systemdUserAdapter).ownedUnit os.Remove
	(*systemdUserAdapter).RepairEnablement (*Cell).updateLineAllows (*systemdUserAdapter).admitStartEffect x3 (*systemdUserAdapter).ownedUnit os.Mkdir os.Symlink
	(*systemdUserAdapter).admitStartEffect (*Cell).updateLineAllows
	(*systemdUserAdapter).capabilityForRoot (*systemdUserAdapter).inspectDirectories
	(*systemdUserAdapter).cleanupPartial (*systemdUserAdapter).removeCreatedUnit
	(*systemdUserAdapter).inspectDirectories os.Mkdir
	(*systemdUserAdapter).openSyncDirectory os.Open
	(*systemdUserAdapter).ownedUnit (*systemdUserAdapter).inspectDirectories openPlainReader
	(*systemdUserAdapter).removeCreatedUnit os.Remove
	(*systemdUserAdapter).sync syncDirectory
	systemdUserDirectories path/filepath.EvalSymlinks
service_systemd_errors.go
	import errors fmt os os/exec regexp strings unicode unicode/utf8
service_systemd_linux.go
	import context golang.org/x/sys/unix os os/exec os/user path/filepath strconv syscall time
service_task_host.go
	import context
service_unsupported.go
service_windows_task.go
	import bytes context encoding/json errors fmt io os path/filepath reflect time
	(*windowsLogonTaskAdapter).Apply createWindowsTaskRecord x2
	(*windowsLogonTaskAdapter).Remove removePrivateFile x2 syncDirectory
	(*windowsLogonTaskAdapter).records privateDir readWindowsTaskRecord x2
	createWindowsTaskRecord (*os.File).Write openPrivateFile syncDirectory
	readWindowsTaskRecord openPrivateFile
service_windows_task_capture.go
	import sync
service_windows_task_identity.go
	import strings
service_windows_task_native_other.go
	import context
service_windows_task_native_windows.go
	import context errors golang.org/x/sys/windows os os/exec path/filepath syscall time unsafe
	windowsTaskTokenUint32 unsafe.Pointer
service_windows_task_xml.go
	import bytes encoding/binary encoding/xml errors io reflect regexp strings unicode unicode/utf16 unicode/utf8
stop_unix.go
	import context errors strconv time
stop_windows.go
	import context errors golang.org/x/sys/windows os os/exec strconv syscall time
	(*Cell).terminateChild (*Cell).stopChildOutcome
	(*Cell).stopPostgres (*Cell).postmaster
	(*Cell).windowsStopRecord readJSON
	attachConsoleProc (*golang.org/x/sys/windows.LazyDLL).NewProc golang.org/x/sys/windows.NewLazySystemDLL
	freeConsoleProc (*golang.org/x/sys/windows.LazyDLL).NewProc golang.org/x/sys/windows.NewLazySystemDLL
	windowsConsoleBreak (*golang.org/x/sys/windows.LazyProc).Call x2
types.go
	import context errors github.com/witwave-ai/witself/internal/runtimeconfig net/http net/url os path/filepath runtime strings sync time
	CanonicalRoot path/filepath.EvalSymlinks
update_abort_linux.go
	import context errors os path/filepath reflect
	(updateStore).decideUpdateAbort (updateStore).readUpdateDisposalRecords (updateStore).recordUpdateAbort (updateStore).settleUpdateAbortFacts (updateStore).withUpdateOperation
	(updateStore).settleUpdateAbortFacts (*Cell).readUpdateLog (*Cell).settleUpdateProgress (updateStore).readUpdatePreparationSet updateAbortFor updateTxnScan
	updateAbortFor updateEvidenceObserver updateTxnSelect
update_admit_cold_linux.go
	import context encoding/json encoding/json/v2 errors github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix os path/filepath strings
	(*updateCommandScope).admitCommandCold (*updateCommandScope).withCommandRead (updateColdObservation).syncUpdateCold (updateColdSource).observeUpdateCold (updateColdWitness).readUpdateAdmissionPG (updateStore).readUpdateAdmissionService updateAdmissionIdentities
	(*updateCommandScope).recheckCommandCold (*updateCommandScope).withCommandRead (updateColdObservation).recheckUpdateCold (updateColdWitness).readUpdateAdmissionPG
	(updateColdWitness).readUpdateAdmissionPG (*updateCopySession).readCopyMember (updateColdWitness).measureUpdatePGSource renderUpdatePGConfig updateAdmissionIdentities updatePGClientConfig updatePGStartRoles
	(updateStore).readUpdateAdmissionService readUpdateAdmissionDescriptor
	readUpdateAdmissionDescriptor (*updateCopySession).readCopyMember
update_admit_linux.go
	import context errors github.com/witwave-ai/witself/internal/localcell/update github.com/witwave-ai/witself/internal/localcell/update/port os path/filepath
	(*updateCommandScope).readUpdateSource (*updateCommandScope).withCommandRead (*Cell).readUpdateLog (updateStore).canInitializeUpdateJournalNames (updateStore).currentUpdateReference (updateStore).readUpdateReapInventory os.ReadDir readManifestBy
	(*updateCommandScope).admitUpdateCold (*updateCommandScope).admitCommandCold (*updateCommandScope).measureUpdateBudget (*updateCommandScope).readUpdateServiceArtifacts
	(*updateCommandScope).reapCommandPreparations (*updateCommandScope).withCommandRead (updateStore).reapUpdatePreparations
	(*updateCommandScope).readUpdateServiceArtifacts (*systemdUserAdapter).ownedUnit readUpdateAdmissionDescriptor
update_attempts_linux.go
	import bytes cmp context golang.org/x/sys/unix maps os reflect slices
	(updateStore).checkUpdateAttemptPreparation (updateStore).readUpdatePreparationSet readUpdateStoreBytes updateMaintenanceBytes
	(updateStore).observeUpdateAttempts (*processSurvey).isUpdatePostgres (*processSurvey).look (*processSurvey).runUpdatePass x2 (*processSurvey).updateNamespace (updateStore).updateExitInertHelper classifyUpdateExit openUpdateExitProcess updateExitOrder
	(updateStore).readUpdateAttempts (updateStore).readUpdateAttemptsWith
	(updateStore).readUpdateAttemptsWith (*Cell).processSurvey (updateStore).checkUpdateAttemptPreparation x2 (updateStore).observeUpdateAttempts (updateStore).withUpdateOperation compareUpdateExitExpectations isUpdatePGPermitRole readUpdatePermits updateAttemptExpectations updateExitOrder updatePGPermitRole x2 updateProcessHolds x2 updateTxnScan validUpdatePermitAttempt
	updateAttemptExpectations updatePGPermitRole validUpdatePermitAttempt
update_barrier.go
	import bytes context encoding/json github.com/witwave-ai/witself/internal/localcell/update io strings
	(*Cell).readUpdateBarrierBoot openRegularBy
	(updateColdObservation).proveUpdateBarrier (*Cell).readUpdateBarrierBoot (*processSurvey).updateNamespace (updateColdSource).checkUpdateColdHolds x2
update_budget_linux.go
	import context encoding/json github.com/witwave-ai/witself/internal/localcell/servicebinding github.com/witwave-ai/witself/internal/localcell/update math os strconv strings time
	(*updateCommandScope).approveUpdateBudget (*updateCommandScope).measureUpdateBudgetWith (*updateCopySession).readCopyMember (updateStore).estimateUpdatePreparationRecordBytes github.com/witwave-ai/witself/internal/localcell/update.CheckBudget github.com/witwave-ai/witself/internal/localcell/update.CheckpointSpace github.com/witwave-ai/witself/internal/localcell/update.ReserveAllocation makeUpdateBudgetObservation measureUpdateRecordBudget observeUpdateCapacityVolume
	(*updateCommandScope).checkUpdateWorkRoom (*updateCommandScope).withCommandRead (updateStore).readUpdateBudgetRoom
	(*updateCommandScope).measureUpdateBudget (*updateCommandScope).measureUpdateBudgetWith
	(*updateCommandScope).measureUpdateBudgetWith (*updateCommandScope).withCommandRead (updateColdWitness).measureUpdatePGSource measureUpdateBudgetVolume measureUpdateCopy
	(updateStore).estimateUpdatePreparationRecordBytes (updatePlan).updatePlanBytes (updateStore).updatePreparationRecordBytes github.com/witwave-ai/witself/internal/localcell/update.CustodyIdentifier github.com/witwave-ai/witself/internal/localcell/update.ReserveAllocation updateBudgetFenceTime updateCopyEstimateOperation x2 updatePlanOperationDigest
	(updateStore).readUpdateBudgetRoom (*UpdateHold).PublicationUnproved (*updateRecordBudgetUse).add x2 (*updateReserveSession).reserveNamed (updateStore).checkUpdateStore (updateStore).withUpdateReserve github.com/witwave-ai/witself/internal/localcell/update.ReserveAllocation readUpdateBudgetVolumeRoom
	(updateStore).readUpdateForwardBudgetRoom (*UpdateHold).PublicationUnproved (updateStore).checkUpdateStore (updateStore).withUpdateReserve readUpdateBudgetVolumeRoom updateForwardRoomDemand
	(updateStore).readUpdateSettlementRoom (updateStore).readUpdateBudgetRoom updateOperation
	makeUpdateBudgetObservation (*updateRecordBudgetUse).add x2
	measureUpdateBudgetVolume measureUpdateCapacityTree observeUpdateCapacityVolume updateReserveVolume
	measureUpdateRecordBudget github.com/witwave-ai/witself/internal/localcell/servicebinding.Encode github.com/witwave-ai/witself/internal/localcell/update.FundedRecoveryStarts renderUpdatePGConfig updateDisposalRecordBytes x3 updateMaintenanceBytes updateTerminalLine
	readUpdateBudgetVolumeRoom calculateUpdateBudgetShortage observeUpdateCapacityVolume
	updateForwardRoomDemand github.com/witwave-ai/witself/internal/localcell/update.FundedRecoveryStarts
update_candidate_linux.go
	import context encoding/json github.com/witwave-ai/witself/internal/id github.com/witwave-ai/witself/internal/localcell/update github.com/witwave-ai/witself/internal/localcell/update/port os strings time
	(*updateCommandScope).measureCommandTarget (*updateCommandScope).withCommandRead (updateStore).measureTargetVersions
	(*updateCommandScope).migrateCommandCandidate (*Cell).readUpdateLog (*Cell).settleUpdateProgress (*updateCommandScope).readCommandCopyEvent (*updateCommandScope).readCommandMigrationCopy (*updateCommandScope).withCommandRead (updateStore).runUpdateMigration
	(*updateCommandScope).readCommandMigrationCopy (*updateCommandScope).keptCommandCold (*updateCopySession).readCopyMember (updateStore).withUpdateOperation
	(*updateCommandScope).startCommandCandidate (*updateCommandScope).keptCommandCold (*updateCommandScope).readCommandCopyEvent (*updateCommandScope).withCommandRead (updateStore).appendUpdateProgress github.com/witwave-ai/witself/internal/localcell/update.ProgressEvidenceKind newUpdateEventLine
update_capacity.go
	import context golang.org/x/sys/unix io/fs maps math math/bits os path
	openUpdateCapacityEntry golang.org/x/sys/unix.Openat2 os.NewFile
	measureUpdateCapacityTree walkUpdateCapacityTree x2
	walkUpdateCapacityTree openUpdateCapacityEntry x2 walkUpdateCapacityTree
update_claim.go
	import bytes context encoding/json errors github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix io os path/filepath slices strings
	(updateStore).advanceUpdateStageRecords (updateStore).checkUpdateStore (updateStore).ensureUpdateStoreRecord x2 (updateStore).removeUpdateStageRecord x2 (updateStore).settleUpdateStoreRecord x2 (updateStore).updateStageClaimPath golang.org/x/sys/unix.Renameat2
	(updateStore).advanceUpdateStageTicket (updateStore).advanceUpdateStageRecords (updateStore).checkUpdateStore x2 (updateStore).settleUpdateStageTicket syncDirectory updateOperation x2
	(updateStore).consumeUpdateStageClaim (updateStore).checkUpdateStore x2 (updateStore).removeUpdateStageRecord (updateStore).updateStageClaimPath (updateStore).updateStageWriteView syncDirectory x2 updateOperation
	(updateStore).ensureUpdateStageDir (updateStore).checkUpdateStore x2 os.Mkdir privateDir x2 syncDirectory
	(updateStore).readUpdateStageClaims (updateStore).checkReadUpdateStore x2 (updateStore).readUpdateStageMembers readUpdateStageNames
	(updateStore).readUpdateStageMembers (updateStore).readUpdateStageTemporary (updateStore).readUpdateStageTickets (updateStore).updateStageClaimPath privateDir readUpdateProgressRecord readUpdateStageNames updateStageObligations
	(updateStore).readUpdateStageTemporary readUpdateStoreBytes
	(updateStore).readUpdateStageTickets (updateStore).readUpdateStageTemporary readUpdateProgressRecord readUpdateStageNames
	(updateStore).removeUpdateStageRecord (updateStore).checkUpdateStore readUpdateStoreBytes removePrivateFile syncDirectory
	(updateStore).settleUpdateStageOpener (*Cell).readUpdateLog (*Cell).settleUpdateLog updateOperation
	(updateStore).settleUpdateStageTicket (updateStore).settleUpdateStoreRecord (updateStore).updateStageWriteView updateOperation
	(updateStore).sweepUpdateStageTemporary (updateStore).removeUpdateStageRecord (updateStore).updateStageWriteView readUpdateStoreBytes updateOperation
	(updateStore).updateStageWriteView (updateStore).readUpdateStageClaims
	(updateStore).writeUpdateStageClaim (updateStore).checkUpdateStore (updateStore).ensureUpdateStageDir (updateStore).ensureUpdateStoreRecord (updateStore).settleUpdateStageOpener (updateStore).updateStageClaimPath (updateStore).updateStageWriteView privateDir x2 readUpdateStoreBytes updateStageObligations updateOperation
	(updateStore).writeUpdateStageTicket (updateStore).ensureUpdateStageDir (updateStore).ensureUpdateStoreRecord (updateStore).settleUpdateStageOpener (updateStore).settleUpdateStoreRecord (updateStore).updateStageClaimPath (updateStore).updateStageWriteView updateOperation
	readUpdateStageNames readUpdateHistoryNames
update_cold.go
update_cold_linux.go
	import bytes context crypto/sha256 encoding/json errors fmt github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix io os os/exec path/filepath reflect regexp slices strconv strings syscall unicode/utf8
	(*Cell).observeUpdateStopped (*Cell).observeUpdateService (*Cell).observeUpdateStoppedProcesses
	(*Cell).readUpdatePGControl parseUpdateWALSegmentBytes
	(*Cell).readUpdateColdPGTree (*Cell).readUpdatePGControl (*os.File).Write x2 os.Mkdir os.MkdirTemp os.Remove os.WriteFile
	(*Cell).verifyUpdateTicketCold (*updateCopySession).readCopyMember
	(updateColdSource).admitUpdateSource openRegularBy
	(updateColdSource).checkUpdateColdHolds (*UpdateHold).RevalidatePair (*startingUpdateHold).RevalidateHostSession updateOperation
	(updateColdObservation).recheckUpdateCold (updateColdSource).observeUpdateColdWithPrior
	(updateColdSource).observeUpdateCold (updateColdSource).observeUpdateColdWithPrior
	(updateColdSource).observeUpdateColdWithPrior (updateColdSource).checkUpdateColdHolds
	(updateColdSource).observeUpdateColdData (*Cell).observeUpdateService (*Cell).observeUpdateStoppedProcesses (updateColdSource).checkUpdateColdHolds
	(updateColdSource).observeUpdateDisposalSource (updateColdSource).observeUpdateColdWithPrior
	(updateColdObservation).syncUpdateCold (*Cell).processSurvey (updateColdSource).checkUpdateColdHolds
	(updateColdObservation).syncUpdateColdWith (updateColdObservation).recheckUpdateCold
	(updateColdWitness).checkUpdateColdAfterCopy (updateColdObservation).recheckUpdateCold
	(updateColdWitness).checkUpdateColdBeforeActivation (updateColdObservation).recheckUpdateCold
	(updateColdWitness).measureUpdatePGSource (updateColdSource).checkUpdateColdHolds x2
	(updateStore).checkUpdateColdBeforeSwitch (*Cell).observeUpdateService (*updateCopySession).readCopyMember x2 (updateStore).checkUpdateStore (updateStore).readUpdatePreparationSet (updateStore).withUpdateOperation
	(updateStore).rebuildUpdateCopyPlan (updateColdObservation).recheckUpdateCold (updateColdSource).observeUpdateColdWithPrior (updateStore).checkUpdateStore (updateStore).withUpdateOperation
	confirmUpdateDeparture golang.org/x/sys/unix.PidfdOpen
	openUpdateColdReader os.OpenFile
	readUpdateColdRecord decodeUpdateLocalRecord openRegularBy
	walkUpdateColdPG walkUpdateTree
update_context_linux.go
	import context
update_copy_linux.go
	import bytes cmp context crypto/sha256 encoding/hex encoding/json errors golang.org/x/sys/unix io math os path slices strings syscall
	(*updateCopySession).admitCopyEffects (*Cell).readUpdateLog
	(*updateCopySession).checkCopyHolds (updateColdSource).checkUpdateColdHolds (updateStore).checkUpdateStore
	(*updateCopySession).copyUpdateFile (*os.File).Write openUpdateCapacityEntry
	(*updateCopySession).createCopyFile golang.org/x/sys/unix.Openat os.NewFile
	(*updateCopySession).fill (*updateCopySession).makeDirectory updateOperation
	(*updateCopySession).giveBack (updateStore).shrinkUpdateReserve updateOperation
	(*updateCopySession).makeDirectory (*updateCopySession).giveBack golang.org/x/sys/unix.Mkdirat
	(*updateCopySession).openDirectory openUpdateCapacityEntry
	(*updateCopySession).observe (*updateCopySession).readCopyMember
	(*updateCopySession).scan (*updateCopySession).compareCopyMember
	(*updateCopySession).sealCopyRecord golang.org/x/sys/unix.Renameat2
	(*updateCopySession).writeUpdateCopyChunk (*os.File).Write (*updateCopySession).giveBack golang.org/x/sys/unix.Fallocate
	(updateStore).copyUpdateCold (*updateCopySession).admitCopyEffects (*updateCopySession).makeDirectory (updateStore).readUpdateReserve (updateStore).withUpdateCopy
	(updateStore).readUpdateCopy (updateStore).withUpdateCopy
	(updateStore).withUpdateCopy (*updateCopySession).setInventoryTemplate (updateStore).withUpdateCopyReader
	measureUpdateCopy (*updateCopySession).setInventoryTemplate measureUpdateCapacityTree updateCopyEstimateOperation
	(updateStore).withUpdateCopyReader (updateStore).withUpdateOperation
	planUpdateCopy readManifestBy
	updateCopyStat openUpdateCapacityEntry
update_copy_port_linux.go
	import context github.com/witwave-ai/witself/internal/id github.com/witwave-ai/witself/internal/localcell/update os
	(*updateCommandScope).checkCommandCopyRoom (*updateCommandScope).checkCommandRoom
	(*updateCommandScope).checkCommandMigrationRoom (*updateCommandScope).readCommandCopyEvent (*updateCommandScope).withCommandRead (updateStore).readUpdateBudgetRoom measureUpdateCapacityTree
	(*updateCommandScope).checkCommandRoom (*updateCommandScope).readCommandCopyEvent (*updateCommandScope).withCommandRead (updateStore).readUpdateBudgetRoom
	(*updateCommandScope).checkCommandStageRoom (*updateCommandScope).checkCommandRoom
	(*updateCommandScope).checkCommandSweptRoom (*updateCommandScope).readCommandCopyEvent (*updateCommandScope).withCommandRead (updateStore).readUpdateBudgetRoom
	(*updateCommandScope).copyCommandCold (*updateCommandScope).readCommandCopyEvent (*updateCommandScope).withCommandRead (updateStore).copyUpdateCold (updateStore).createUpdateReserve (updateStore).shrinkUpdateReserve
	(*updateCommandScope).finishCommandCopy (*updateCommandScope).readCommandCopyEvent (*updateCommandScope).withCommandRead (updateStore).appendUpdateProgress github.com/witwave-ai/witself/internal/localcell/update.CopyProgress newUpdateEventLine
	(*updateCommandScope).readCommandCopyEvent (*Cell).observeUpdateProgress (updateStore).readUpdateEventStart (updateStore).withUpdateOperation
	(*updateCommandScope).recheckCommandSource (*updateCommandScope).readCommandCopyEvent (*updateCommandScope).withCommandRead
	(*updateCommandScope).startCommandCopy (*updateCommandScope).readCommandCopyEvent (*updateCommandScope).withCommandRead (updateStore).appendUpdateProgress github.com/witwave-ai/witself/internal/localcell/update.ProgressEvidenceKind newUpdateEventLine
update_custody_linux.go
	import context errors github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix maps os path slices strings
	(updateStore).settleUpdateCustody (*updateCopySession).readUpdateTicketInventory (*updateCopySession).settleUpdateCopyCustody (updateStore).readUpdateFinalSQL (updateStore).readUpdateTicketProgress (updateStore).removeUpdatePGSettings (updateStore).withUpdateOperation readUpdatePermits updateProcessHolds x2 updateTicketSQLTargetMatches x2
	(*updateCopySession).settleUpdateCopyCustody golang.org/x/sys/unix.Unlinkat x3 readUpdateCustody updateCustodyAbsent x2 updateProcessHolds
	readUpdateCustody updateCustodyAbsent x3
update_forward_pg_linux.go
	import context errors github.com/witwave-ai/witself/internal/id github.com/witwave-ai/witself/internal/localcell/update os strings
	(updateStore).withUpdateForwardPG (*Cell).readUpdateLog (*updateCommandScope).readCommandSelection (updateStore).checkUpdatePGDeparture (updateStore).readUpdateAttempts (updateStore).readUpdateTicketProgress (updateStore).withUpdateOperation
	(updateStore).recoverUpdateForwardPG (updateStore).readUpdateFinalSQL (updateStore).recoverUpdatePostgres updatePGPermitRole
	(updateStore).persistUpdateForwardSQL (updateStore).readUpdateAttempts (updateStore).removeUpdateProofRole (updateStore).updatePrivatePGLaunchedHere
	(updateStore).readUpdateForwardPassword (*updateCopySession).readCopyMember (*updateCopySession).readUpdateTicketInventory
update_forward_linux.go
	import context github.com/witwave-ai/witself/internal/localcell/update github.com/witwave-ai/witself/internal/localcell/update/port os
	(*updateCommandScope).appendCommandSwitchCommit (*Cell).readUpdateOpening (*updateCommandScope).readCommandForwardRoom (updateStore).continueUpdateProgress commandEvidence updateOperation
	(*updateCommandScope).forwardCommandUpdate (*updateCommandScope).finishCommandForward (*updateCommandScope).withCommandRead (updateStore).readUpdateForwardBudgetRoom x4
	(*updateCommandScope).finishCommandForward (*Cell).readUpdateOpening (*updateCommandScope).appendCommandSwitchCommit (*updateCommandScope).closeCommandCandidate (*updateCommandScope).departCommandPostgres x4 (*updateCommandScope).keptTargetVersions (*updateCommandScope).observeCommandPhysical (*updateCommandScope).readCommandForwardRoom x3 (*updateCommandScope).readCommandSelection (*updateCommandScope).releaseCommandForwardRoom (updateStore).continueUpdateProgress (updateStore).landUpdateOperation (updateStore).persistUpdateForwardSQL (updateStore).prepareUpdateMoveTicket (updateStore).readUpdateForwardBudgetRoom x5 (updateStore).recoverUpdateForwardPG (updateStore).settleUpdateCustody commandEvidence github.com/witwave-ai/witself/internal/localcell/update.NextUpdateStep x2 updateForwardArm updateOperation
	(*updateCommandScope).readCommandForwardRoom (updateStore).inspectUpdateReserve updateOperation
	(*updateCommandScope).releaseCommandForwardRoom (*updateCommandScope).readCommandForwardRoom (updateStore).readUpdateReserve (updateStore).releaseUpdateReserve (updateStore).shrinkUpdateReserve
	(*updateCommandScope).departCommandPostgres (updatePGDeparture).checkUpdatePGDepartureFinal (updateStore).departUpdatePostgres
	(*updateCommandScope).readCommandSelection (updateStore).readUpdateTicketProgress (updateStore).selectCommandSwitch
	commandEvidence commandSwitch judgeCommandSwitch x2 updateSwitchLater
update_discard_linux.go
	import context errors github.com/witwave-ai/witself/internal/localcell/update github.com/witwave-ai/witself/internal/localcell/update/port os path/filepath
	(*updateCommandScope).backOutCommandAbort (*updateCommandScope).withCommandAbortStep (updateStore).backOutUpdate
	(*updateCommandScope).decideCommandAbort (*updateCommandScope).withCommandAbortStep (updateStore).decideUpdateAbort
	(*updateCommandScope).readCommandSwitch (*Cell).observeUpdateProgressPrefix (*Cell).readUpdateOpening (*updateCommandScope).withCommandRead (updateStore).readCommandSwitchPreparation commandSwitch updateReadingRefusal updateSwitchLater
	(*updateCommandScope).releaseCommandAbort (*updateCommandScope).withCommandAbortStep (updateStore).disposeUpdateAbortReserve
	(*updateCommandScope).withCommandAbortStep (*updateCommandScope).withCommandRead (updateStore).selectCommandSwitch
	(updateStore).selectCommandSwitch (updateStore).readCommandSwitchPreparation judgeCommandSwitch
	judgeCommandSwitch commandSwitch updateTxnScan
	(updateStore).readCommandSwitchPreparation (updateStore).readUpdatePreparationSet readUpdateStoreBytes
	commandSwitch updateTxnSwitchBinding
update_final_linux.go
	import context errors github.com/witwave-ai/witself/internal/localcell/update github.com/witwave-ai/witself/internal/localcell/update/port
	(*updateCommandScope).readCommandFinal (*Cell).observeUpdateStoppedProcesses (*Cell).readUpdateOpening x2 (*updateCommandScope).readClosedUpdateDirection (*updateCommandScope).withCommandRead (updateStore).readCommandSwitchPreparation commandSwitch updateReadingRefusal updateTxnScan
update_dispose_linux.go
	import context github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix io os reflect
	(*updateDisposalSession).checkDisposalDeparture (*updateDisposalSession).disposalHeld
	(*updateDisposalSession).disposalAbsent (*updateDisposalSession).disposalHeld statUpdateDisposal
	(*updateDisposalSession).disposalEffect (*updateDisposalSession).disposalHeld x2
	(*updateDisposalSession).disposalHeld updateProcessHolds
	(*updateDisposalSession).proveDisposalSource (*updateCopySession).compareCopyTree (*updateCopySession).readCopyInventory (*updateDisposalSession).disposalHeld (*updateDisposalSession).disposalSourceInPlace (updateColdSource).observeUpdateDisposalSource statUpdateDisposal
	(*updateDisposalSession).publishUpdateDisposal (*updateDisposalSession).checkDisposalDeparture (*updateDisposalSession).disposalHeld x3 (*updateDisposalSession).proveDisposalSource (*updateDisposalSession).recheckDisposalSource (*updateDisposalSession).syncDisposalRecord (updateStore).readUpdateDisposalRecords (updateStore).readUpdatePreparationSet (updateStore).writeUpdateDisposalRecord statUpdateDisposal x4 walkUpdateDisposal x2
	(*updateDisposalSession).projectUpdateDisposal (*updateDisposalSession).disposalAbsent (*updateDisposalSession).disposalHeld x2 (updateStore).readUpdateDisposalRecords statUpdateDisposal x2 updateDisposalRecordBytes
	(*updateDisposalSession).readUpdateDisposal (*updateDisposalSession).projectUpdateDisposal (updateStore).syncUpdateDisposalRecord
	(*updateDisposalSession).recheckDisposalSource (updateColdSource).observeUpdateDisposalSource
	(*updateDisposalSession).settleUpdateDisposal (*updateDisposalSession).disposalAbsent x2 (*updateDisposalSession).disposalEffect x6 (*updateDisposalSession).disposalHeld x3 (*updateDisposalSession).disposalSourceInPlace x2 (*updateDisposalSession).proveDisposalSource (*updateDisposalSession).recheckDisposalSource (*updateDisposalSession).syncDisposalRecord (updateStore).readUpdateDisposalRecords (updateStore).writeUpdateDisposalRecord golang.org/x/sys/unix.Unlinkat x2 statUpdateDisposal x2 updateDisposalRecordBytes updateRemainderProfileMember walkUpdateDisposal x2
	(*updateDisposalSession).syncDisposalRecord (*updateDisposalSession).disposalHeld (updateStore).syncUpdateDisposalRecord
	(updateStore).withUpdateDisposal (updateStore).withUpdateOperation
	statUpdateDisposal golang.org/x/sys/unix.Openat2
	walkUpdateDisposal (*updateDisposalSession).disposalEffect (*updateDisposalSession).disposalSourceInPlace golang.org/x/sys/unix.Unlinkat openUpdateCapacityEntry statUpdateDisposal updateRemainderProfileMember
	walkUpdateDisposalChildren (*updateDisposalSession).disposalEffect statUpdateDisposal x2 walkUpdateDisposal
update_exit_linux.go
	import cmp context errors github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix path/filepath slices strconv strings time
	(updateStore).observeUpdateExitAttempt openUpdateExitProcess x3 updateExitObserve updateExitFinalCheck
	(updateStore).observeUpdateMigrationExit (*Cell).processSurvey updateExitMigration updateExitObserve updateMigrationExitObservation
	(updateStore).proveUpdateDeparture (*Cell).processSurvey golang.org/x/sys/unix.PidfdSendSignal updateExitFinalCheck
	(updateStore).proveUpdateExit updateExitFinalCheck
	(updateStore).proveUpdateExitStage (*processSurvey).runUpdatePass classifyUpdateExit updateExitFinalCheck openUpdateExitProcess updateExitObserve updateProcessHolds
	(updateStore).proveUpdateExitWithMode (*processSurvey).updateNamespace (updateStore).checkUpdatePermitScope (updateStore).updateExitInertHelper compareUpdateExitExpectations compareUpdateMigrationExitLaunches openUpdateExitProcess readUpdatePermits updateExitObserve updateExitFinalCheck updateExitOrder updateMigrationExitObservation updateProcessHolds validUpdateExitProofMode validUpdatePermitAttempt
	(updateStore).stopUpdateExitProcess updateProcessHolds
	(updateStore).updateExitInertHelper openUpdateExitProcess
	compareUpdateExitExpectations updateExitOrder validUpdatePermitAttempt
	compareUpdateMigrationExitLaunches compareUpdateExitExpectations updateMigrationExitExpectations
	openUpdateExitProcess golang.org/x/sys/unix.PidfdOpen
	updateExitOrder updatePGPermitRole x2
	updateMigrationExitExpectations updatePGPermitRole
	validUpdateExitProofMode updateExitMigration updateExitObserve
	waitUpdateExitProcess golang.org/x/sys/unix.Ppoll
update_event_linux.go
	import context encoding/json errors github.com/witwave-ai/witself/internal/id github.com/witwave-ai/witself/internal/localcell/update os reflect time
	(updateStore).continueUpdateProgress (*Cell).observeUpdateProgress (*Cell).sameUpdateEvidenceLog (*Cell).settleUpdateProgress (*Cell).updateProgressFenceAllows (updateStore).appendUpdateProgress (updateStore).readUpdateEventLanding (updateStore).readUpdateEventSelection (updateStore).readUpdateEventStart x2 (updateStore).updateEventHeld x3 (updateStore).withUpdateOperation github.com/witwave-ai/witself/internal/localcell/update.CommitProgress updateEventLine updateLandingPublicationReceipt updateOperation updateTxnScan updateTxnSwitchBinding
	(updateStore).readUpdateEventLanding (updateLanding).recheckUpdateLandParents (updateLanding).recheckUpdateLandTrees (updateStore).readUpdateLandingNames (updateStore).withUpdateLandingNames github.com/witwave-ai/witself/internal/localcell/update.LandedProgress github.com/witwave-ai/witself/internal/localcell/update.ReadMoveTicket openUpdateLandDir readUpdateLandOldControl readUpdateStoreBytes x3 updateLandingPublicationReceipt
	(updateStore).readUpdateEventSelection (*Cell).joinUpdateEvidence readUpdateStoreBytes updateTxnSelect
	(updateStore).readUpdateEventStart (*Cell).readUpdateLog (*Cell).updateFenceAbsent (*Cell).updateProgressFenceAllows (updateStore).readUpdatePreparationSet (updateStore).updateEventHeld
	(updateStore).updateEventHeld (*UpdateHold).PublicationUnproved (updateStore).checkUpdateStore
	updateEventLine newUpdateEventLine
update_evidence.go
	import context crypto/rand github.com/witwave-ai/witself/internal/localcell/lockfile github.com/witwave-ai/witself/internal/localcell/update reflect
	(*Cell).collectUpdateEvidence (*Cell).joinUpdateEvidence (*Cell).loadUpdateStableOwner (*Cell).readUpdateEvidenceScope (*Cell).readUpdateIdleEvidence (*Cell).readUpdateLog (*Cell).readUpdateStableOwner (*UpdateHold).RevalidatePair x2 (updateStore).readUpdatePreparationSet x2 privateDir readUpdateStoreBytes updateOperation x2
	(*Cell).joinUpdateEvidence (*Cell).readUpdateLog (*Cell).sameUpdateEvidenceLog (*UpdateHold).RevalidatePair x3 (updateStore).currentUpdateReference github.com/witwave-ai/witself/internal/localcell/update.BindingCommitment commandSwitch x2 judgeCommandSwitch x2 updateEvidenceObserver updateOperation x3 updateSwitchLater x2
	(*Cell).observeUpdateEvidence (*Cell).collectUpdateEvidence (*Cell).observeUpdateProgress
	(*Cell).readUpdateEvidenceScope readUpdateStoreFileLimited
	(*Cell).readUpdateIdleEvidence (*Cell).readUpdateEvidenceScope (*Cell).readUpdateLog (*Cell).sameUpdateEvidenceLog x2 (*UpdateHold).RevalidatePair x2 (updateStore).readUpdateReapInventory newUpdateStore updateOperation x2
	(*Cell).sameUpdateEvidenceLog (*Cell).sameUpdateLogDirectory
	(updateStore).readUpdateEvidence (*Cell).collectUpdateEvidence (*Cell).settleUpdateProgress (*UpdateHold).RevalidatePair updateOperation
update_fence.go
	import bytes context encoding/json errors io os time
	(*Cell).readMaintenanceFence readMaintenanceFenceJSON
	(*Cell).readMaintenanceFenceWith privateDir
	readMaintenanceFenceJSON openRegular
update_hold_linux.go
	import context errors os sync syscall
	(*Cell).HoldUpdate (*Cell).holdUpdate
	(*Cell).HoldUpdateForStart (*Cell).holdUpdate
	(*Cell).holdUpdate (*UpdateHold).check acquireLock os.OpenFile
	(*UpdateHold).RevalidatePair (*UpdateHold).check
update_land_linux.go
	import context crypto/sha256 encoding/hex errors fmt github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix io maps os path slices
	(updateLanding).finishUpdateLanding (updateLanding).observeUpdateLand x2 (updateLanding).recheckUpdateLandParents x2 (updateLanding).recheckUpdateLandTrees x3 golang.org/x/sys/unix.Mkdirat golang.org/x/sys/unix.Renameat2 openUpdateLandDir x2 readUpdateLandOldControl readUpdateStoreBytes
	(updateLanding).observeUpdateLand digestUpdateLandTree x2 openUpdateLandDir readUpdateLandOldControl
	(updateLanding).recheckUpdateLandParents openUpdateLandParents
	(updateLanding).recheckUpdateLandTrees (updateLanding).recheckUpdateLandTrees openUpdateLandDir x2 readUpdateLandOldControl x2 readUpdateStoreBytes
	(updateLanding).updateLandEffect (updateLanding).recheckUpdateLandParents (updateLanding).recheckUpdateLandTrees openUpdateLandDir readUpdateLandOldControl readUpdateStoreBytes
	digestUpdateLandTree walkUpdateTree
	openUpdateLandDir golang.org/x/sys/unix.Openat2 os.NewFile
	openUpdateLandParents openUpdateLandDir
	runUpdateLanding openUpdateLandParents
	walkUpdateTree golang.org/x/sys/unix.Openat2 openUpdateCapacityEntry os.NewFile walkUpdateTree
update_land_step_linux.go
	import bytes context github.com/witwave-ai/witself/internal/localcell/update os
	(updateStore).landUpdateOperation (*Cell).readUpdateMark (*updateCopySession).readCopyMember (updateStore).landUpdateData (updateStore).prepareUpdateMoveTicketAt (updateStore).publishUpdateManifest (updateStore).publishUpdateReference (updateStore).readUpdateTicketProgress (updateStore).updateLandingReference (updateStore).withUpdateOperation digestUpdateLandTree openUpdateLandDir readUpdateStoreBytes updateLandingPublicationReceipt x3 updateTxnScan updateTxnSelect updateTxnSwitchBinding
update_log.go
	import bytes context crypto/sha256 encoding/json errors github.com/witwave-ai/witself/internal/localcell/update io os path/filepath strings sync time
	(*Cell).changeUpdateLog (*Cell).observeUpdateLog x2 (*Cell).sameUpdateLogDirectory (*Cell).updateFenceAbsent (*UpdateHold).RevalidatePair (*os.File).Truncate (*os.File).Write (updateStore).checkUpdateStore openRegularWriter syncDirectory updateOperation x2 writeUpdateJournalBytes
	(*Cell).closeUpdateLog (*Cell).changeUpdateLog
	(*Cell).observeUpdateLog (*Cell).observeUpdateLogCleanup (*Cell).sameUpdateLogDirectory
	(*Cell).readUpdateLog (*Cell).observeUpdateLog (*Cell).observeUpdateLogCleanup openRegular
	(*Cell).settleUpdateLog (*Cell).changeUpdateLog
	(*updateStore).openUpdateLog (*Cell).observeUpdateLog x3 (*Cell).sameUpdateLogDirectory (*UpdateHold).PublicationUnproved (*os.File).Write x2 (updateStore).checkUpdateStore (updateStore).updatePreparationRecords openRegularWriter os.ReadDir readUpdateStoreFile x2 syncDirectory x2 updateOperation
	(updateStore).acknowledgeUpdateMaintenance (*Cell).observeUpdateProgress (*Cell).observeUpdateStopped (*Cell).readUpdateLog (*Cell).settleUpdateLog (updateStore).checkUpdateMaintenancePreparation (updateStore).checkUpdateStore (updateStore).settleUpdateStoreRecord readUpdateStoreBytes updateMaintenanceBytes
	(updateStore).checkUpdateMaintenancePreparation (updateStore).checkUpdateStore privateDir x2 readUpdateStoreBytes
	(updateStore).publishUpdateMaintenance (*Cell).settleUpdateLog (updateStore).checkUpdateMaintenancePreparation (updateStore).settleUpdateStoreRecord (updateStore).writeUpdateStoreRecord readUpdateStoreBytes updateMaintenanceBytes updateOperation
	(updateStore).settleUpdateStoreRecord (updateStore).checkUpdateStore x2 readUpdateStoreBytes syncDirectory updateOperation
	writeUpdateOpenBytes (*os.File).Write
update_owner.go
	import context encoding/json github.com/witwave-ai/witself/internal/localcell/lockfile github.com/witwave-ai/witself/internal/localcell/update io os time
	(*Cell).loadUpdateStableOwner decodeUpdateLocalRecord openUpdateOwnerRecord x2 readManifestBy
	(*Cell).matchesUpdatePreparation (updateStore).readUpdatePreparationSet
	(*Cell).readUpdateStableOwner (*Cell).loadUpdateStableOwner (*UpdateHold).RevalidatePair x2 updateOperation x2
	openUpdateOwnerRecord openPrivateReader openRegularBy
update_permit.go
	import bytes context encoding/json errors github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix io io/fs os path/filepath slices strconv strings
	(updateStore).beginUpdatePermit (updateStore).checkUpdatePermitScope (updateStore).ensureUpdateStoreRecord (updateStore).reapUpdatePermit isUpdatePGPermitRole os.Mkdir x2 privateDir x2 readUpdatePermits syncDirectory x2 updateOperation updatePGPermitRole updatePermitNextNumber updateProcessHolds x4
	(updateStore).checkUpdatePermitScope readUpdateStoreBytes
	(updateStore).reapUpdatePermit golang.org/x/sys/unix.Openat golang.org/x/sys/unix.Openat2 golang.org/x/sys/unix.Unlinkat x2 os.NewFile updateProcessHolds x3
	(updateStore).writeUpdatePermit (updateStore).ensureUpdateStoreRecord readUpdatePermit
	classifyUpdatePermit updatePGPermitRole x2 validUpdatePermitAttempt
	isUpdatePGPermitRole updatePGPermitRole x2
	observeUpdatePermit readUpdateStoreBytes validUpdatePermitAttempt
	readUpdatePermit observeUpdatePermit
	readUpdatePermits observeUpdatePermit updatePermitNextNumber
	updatePermitBudgetAllows updatePGPermitRole x2
	updatePermitDir privateDir
	updatePermitNames os.Open
update_pgconfig.go
	import fmt path/filepath slices
update_plan.go
	import bytes encoding/json github.com/witwave-ai/witself/internal/localcell/update strconv strings
	(updatePlan).matchesUpdatePreparation github.com/witwave-ai/witself/internal/localcell/update.CustodyIdentifier github.com/witwave-ai/witself/internal/localcell/update.ValidSet updatePlanOperationDigest
	(updatePlan).updatePlanIntent github.com/witwave-ai/witself/internal/localcell/update.BindingCommitment
	(updatePlan).validUpdatePlan github.com/witwave-ai/witself/internal/localcell/update.ReserveAllocation github.com/witwave-ai/witself/internal/localcell/update.ValidSet
	(updateStore).updatePreparationRecords (updatePlan).updatePlanBytes
	(updateStore).updatePreparationRecordBytes (updateStore).updatePreparationRecords
	decodeUpdatePlan (updatePlan).updatePlanBytes
update_physical_read_linux.go
	import bytes context errors github.com/witwave-ai/witself/internal/localcell/update github.com/witwave-ai/witself/internal/localcell/update/port os
	(*updateCommandScope).observeCommandPhysical (*Cell).readUpdateOpening x2 (*Cell).settleUpdateProgress (*updateCommandScope).landedUpdateTicket (*updateCommandScope).readClosedUpdateDirection (*updateDisposalSession).disposalHeld (*updateDisposalSession).projectUpdateDisposal (updateStore).readUpdateAttemptsWith (updateStore).readUpdatePhysicalReserve (updateStore).updatePrivatePGOrigin (updateStore).withUpdateOperation updateTxnScan
	(*updateCommandScope).readClosedUpdateDirection (*Cell).settleUpdateProgress (updateStore).readUpdatePreparationSet readUpdateTerminal updateOpeningObservation
	(*updateCommandScope).readCommandPhysical (*updateCommandScope).observeCommandPhysical (*updateCommandScope).withCommandRead
	(*updateDisposalSession).readUpdatePhysicalTerminal readUpdateTerminal statUpdateDisposal
	(*updateDisposalSession).readUpdatePhysicalData (*updateDisposalSession).disposalHeld (*updateDisposalSession).readUpdatePhysicalNames (updateStore).readPhysicalUpdateMoveTicket (updateStore).readUpdatePreparationSet
	(*updateDisposalSession).readUpdatePhysicalLayout (*updateDisposalSession).disposalHeld (*updateDisposalSession).observeUpdateRecoverySource
	(*updateDisposalSession).readUpdatePhysicalCandidate (updateStore).readUpdatePostgresStopState openUpdatePGDir statUpdateDisposal
	(*updateDisposalSession).readUpdatePhysicalSQL (*updateDisposalSession).disposalHeld (updateStore).readUpdateFinalSQL updateTicketSQLTargetMatches
	(*updateDisposalSession).readUpdatePhysicalSettings openUpdateLandDir readUpdateCustody
	(*updateDisposalSession).readUpdatePhysicalReference (*updateDisposalSession).disposalHeld (updateStore).currentUpdateReference
	(*updateDisposalSession).readUpdatePhysicalNames (*updateCopySession).readCopyMember (*updateDisposalSession).disposalHeld x2 (updateStore).readUpdateLandingNames openUpdateLandDir readUpdateStoreBytes updateTxnSwitchBinding
	(updateStore).readUpdatePhysicalReserve (updateStore).checkUpdateStore (updateStore).useUpdateReserve
	updatePhysicalPrograms updatePGPermitRole
update_port_linux.go
	import context github.com/witwave-ai/witself/internal/localcell/update github.com/witwave-ai/witself/internal/localcell/update/port sync
	(*Cell).WithCommandUpdate (*Cell).withUpdateStore (*updateCommandScope).advanceCommandStageTicket x2 (*updateCommandScope).consumeCommandStageClaim x2 (*updateCommandScope).issueCommandStageTicket x2 (*updateCommandScope).normalizeCommandOpening x2 (*updateCommandScope).admitUpdateCold x2 (*updateCommandScope).beginCommandUpdate x2 (*updateCommandScope).backOutCommandAbort x2 (*updateCommandScope).checkCommandCopyRoom x2 (*updateCommandScope).checkCommandMigrationRoom x2 (*updateCommandScope).checkCommandStageRoom x2 (*updateCommandScope).checkCommandSweptRoom x2 (*updateCommandScope).copyCommandCold x2 (*updateCommandScope).decideCommandAbort x2 (*updateCommandScope).finishCommandCopy x2 (*updateCommandScope).measureCommandTarget x2 (*updateCommandScope).migrateCommandCandidate x2 (*updateCommandScope).openCommandUpdate x2 (*updateCommandScope).prepareCommandUpdate x2 (*updateCommandScope).proveCommandCandidate x2 (*updateCommandScope).quiesceCommandUpdate x2 (*updateCommandScope).readCommandClaims x2 (*updateCommandScope).readCommandFinal x2 (*updateCommandScope).readCommandPhysical x2 (*updateCommandScope).readCommandPrefix x2 (*updateCommandScope).readCommandRoom x2 (*updateCommandScope).readCommandSwitch x2 (*updateCommandScope).readCommandTargetVersions x2 (*updateCommandScope).readCommandVolume x2 (*updateCommandScope).readUpdateSource x2 (*updateCommandScope).recheckCommandSource x2 (*updateCommandScope).reapCommandPreparations x2 (*updateCommandScope).releaseCommandAbort x2 (*updateCommandScope).settleCommandStageTicket x2 (*updateCommandScope).settleCommandUpdate x2 (*updateCommandScope).forwardCommandUpdate x2 (*updateCommandScope).startCommandCandidate x2 (*updateCommandScope).startCommandCopy x2 (*updateCommandScope).sweepCommandStageRecord x2 (*updateCommandScope).useCommandTarget x2 (*updateCommandScope).writeCommandStageClaim x2
	(*Cell).withUpdateStore (*UpdateHold).RevalidatePair (*updateCommandScope).checkCommandScope x2 (*updateCommandScope).closeCommandCandidate (updateStore).underUpdateColdSource newUpdateStore updateOperation
	(*updateCommandScope).checkCommandScope (*UpdateHold).PublicationUnproved (updateStore).checkUpdateStore updateOperation x3
	(*updateCommandScope).withCommandRead (*updateCommandScope).checkCommandScope x2
	(*updateCommandScope).readCommandPrefix (*Cell).readUpdateLog (*updateCommandScope).withCommandRead
	(*updateCommandScope).readCommandClaims (*updateCommandScope).withCommandRead (updateStore).readUpdateStageClaims
	(*updateCommandScope).readCommandVolume (*updateCommandScope).withCommandRead observeUpdateCapacityVolume
	(*updateCommandScope).readCommandTargetVersions (*updateCommandScope).withCommandRead (updateStore).readUpdateTargetVersions
	updateCommandScope updateLandingPublicationReceipt updateOpeningReceipts
update_postgres_linux.go
	import bytes context errors github.com/jackc/pgx/v5/pgconn golang.org/x/sys/unix io net os path/filepath slices strconv strings sync/atomic syscall time
	(updateStore).checkUpdatePGCopy (*Cell).readUpdatePGControl (updateStore).withUpdateTargetPostgres readUpdatePermits readUpdateStoreBytes x3 updatePGPermitRole updatePermitNextNumber
	(updateStore).prepareUpdatePGProfile (updateStore).ensureUpdateStoreRecord os.Mkdir privateDir readUpdateStoreBytes x2 syncDirectory x2 updateOperation updateProcessHolds x3
	(updateStore).removeUpdatePGSettings (updateStore).withUpdateOperation updateProcessHolds
	(updateStore).runUpdatePostgres (updateStore).checkUpdatePermitScope openUpdatePGDir x3 renderUpdatePGConfig updatePGClientConfig updatePGPermitRole updatePGStartRoles updateProcessHolds
	(updateStore).updatePGCommand updatePGPermitRole
	(updateStore).waitUpdatePG readUpdateStoreBytes x2 updateProcessHolds x2
	checkUpdatePGBackend os.ReadFile
	checkUpdatePGControl isUpdatePGPermitRole updatePGPermitRole x2
	checkUpdatePGPrevious isUpdatePGPermitRole openUpdateExitProcess updatePGPermitRole x3
	dialUpdatePG (*net.Dialer).DialContext (*net.UnixListener).Close golang.org/x/sys/unix.GetsockoptUcred
	openUpdatePGDir golang.org/x/sys/unix.Openat2 os.NewFile
	removeUpdatePGProfile golang.org/x/sys/unix.Unlinkat openUpdatePGDir x3 readUpdateStoreFileLimited
	withUpdatePGSession (*net.UnixListener).Close
	sameUpdatePGDir openUpdatePGDir
update_pgdepart_linux.go
	import bytes context errors github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix maps os reflect slices
	(updateStore).checkUpdatePGDeparture (*updateCommandScope).readCommandSelection (updatePGDeparture).readUpdatePGDeparture x2 (updateStore).syncUpdateDisposalRecord (updateStore).withUpdateOperation updateAttemptExpectations updateOperation updateTxnScan
	(updateStore).departUpdatePostgres (updatePGDeparture).checkUpdatePGDepartureFinal x9 (updatePGDeparture).finishUpdatePGDeparture (updatePGDeparture).readUpdatePGDepartureAttempts x3 (updateStore).checkUpdatePGDeparture (updateStore).hardAbortUpdatePostgres (updateStore).proveUpdateRestrictedExit (updateStore).stopUpdatePostgres x2 updateExitFinalCheck updateOperation
	(updatePGDeparture).checkUpdatePGDepartureFinal (updatePGDeparture).readUpdatePGDepartureFinal (updatePGDeparture).recheckUpdatePGDeparture (updatePGDeparture).updatePGDepartureHeld (updateStore).checkUpdateSQLShutdown (updateStore).updatePrivatePGOrigin
	(updatePGDeparture).finishUpdatePGDeparture (updatePGDeparture).checkUpdatePGDepartureFinal x5 (updatePGDeparture).readUpdatePGDepartureFinal (updatePGDeparture).recheckUpdatePGDeparture (updatePGDeparture).updatePGDepartureHeld x2 readUpdatePermits
	(updatePGDeparture).readUpdatePGDeparture (*updateCommandScope).readCommandSelection (updatePGDeparture).readUpdatePGDepartureProgress (updatePGDeparture).updatePGDepartureHeld (updateStore).readUpdateDisposalRecords compareUpdateExitExpectations readUpdatePermits statUpdateDisposal x4 updateAbortFor updateAttemptExpectations updateTxnScan updateTxnSelect
	(updatePGDeparture).readUpdatePGDepartureAttempts (updatePGDeparture).recheckUpdatePGDeparture (updatePGDeparture).updatePGDepartureHeld (updateStore).readUpdateAttempts compareUpdateExitExpectations
	(updatePGDeparture).readUpdatePGDepartureFinal (updatePGDeparture).updatePGDepartureHeld (updateStore).readUpdateFinalSQL
	(updatePGDeparture).readUpdatePGDepartureProgress (*Cell).observeUpdateProgress (*Cell).readUpdateLog (*Cell).sameUpdateEvidenceLog (updatePGDeparture).updatePGDepartureHeld (updateStore).readUpdatePreparationSet readUpdateStoreBytes statUpdateDisposal updateMaintenanceBytes
	(updatePGDeparture).recheckUpdatePGDeparture (updatePGDeparture).readUpdatePGDeparture (updateStore).withUpdateOperation
	(updatePGDeparture).updatePGDepartureHeld (*UpdateHold).PublicationUnproved updateProcessHolds
update_pgstop_linux.go
	import context errors golang.org/x/sys/unix io os path/filepath slices strconv strings
	(updateStore).finishUpdatePGStop (updatePGDeparture).checkUpdatePGDepartureFinal updateProcessHolds
	(updateStore).stopUpdatePostgres updateExitFinalCheck
	(updateStore).readStoppedUpdatePostgres (updateStore).readUpdatePostgresStopState openUpdatePGDir x3 readUpdatePGLeftover x2 updatePGStopEntry
	(updateStore).readUpdatePostgresStopState (*Cell).readUpdatePGControl (updateStore).withUpdateTargetPostgres openUpdatePGDir updateProcessHolds
	(updateStore).reapUpdatePGStopEntries golang.org/x/sys/unix.Unlinkat updateProcessHolds x2
	updatePGStopEntry golang.org/x/sys/unix.Openat
update_prefix_linux.go
	import bytes context errors github.com/witwave-ai/witself/internal/localcell/update github.com/witwave-ai/witself/internal/localcell/update/port os strings
	(*Cell).readUpdateOpening (*Cell).observeUpdateProgressPrefix (*Cell).readUpdateLog (*Cell).readUpdateMark (*Cell).sameUpdateEvidenceLog (updateStore).readUpdatePreparationSet readUpdateStoreFile readUpdateTerminal updateOpeningObservation x2 updateOpeningReceipts updateMaintenanceBytes
	(*updateCommandScope).normalizeCommandOpening (*Cell).readUpdateOpening (*updateCommandScope).settleCommandOpening (*updateCommandScope).withCommandRead
	(*updateCommandScope).settleCommandOpening (*Cell).settleUpdateLog (*Cell).settleUpdateProgress (updateStore).publishUpdateMaintenance github.com/witwave-ai/witself/internal/localcell/update.NextUpdateStep readUpdateStoreFile updateOpeningObservation updateMaintenanceBytes
update_progress.go
	import bytes context crypto/sha256 encoding/json errors fmt github.com/witwave-ai/witself/internal/localcell/update os path/filepath strings time
	(*Cell).checkUpdateDerived (*Cell).readUpdateDerivedIntent (*Cell).updateRecordPath readUpdateStoreBytes
	(*Cell).observeUpdateProgress (*Cell).observeUpdateProgressPrefix
	(*Cell).observeUpdateProgressPrefix (*Cell).checkUpdateDerived (*Cell).matchesUpdatePreparation (*Cell).updateProgressFenceAllows os.ReadDir privateDir x3 readUpdateProgressRecord x2 readUpdateStoreBytes validateUpdateProgressProof x2 updateMaintenanceBytes
	(*Cell).readUpdateDerivedIntent (*Cell).updateIntentPath readUpdateStoreBytes
	(*Cell).settleUpdateProgress (*Cell).observeUpdateProgressPrefix x2 (*Cell).settleUpdateLog x2 (*Cell).updateFenceAbsent (*UpdateHold).PublicationUnproved (updateStore).checkUpdateStore x2 readUpdateTerminal updateOperation
	(updateStore).appendUpdateProgress (*Cell).changeUpdateLog (*Cell).observeUpdateProgress x2 (*Cell).readUpdateLog (*Cell).settleUpdateLog (*Cell).updateProgressFenceAllows (updateStore).checkUpdateStore x2 (updateStore).ensureUpdateStoreRecord x2 github.com/witwave-ai/witself/internal/localcell/update.ProgressEvidenceKind updateOperation validateUpdateProgressProof
	(updateStore).writeUpdateDerived (*Cell).readUpdateDerivedIntent (*Cell).readUpdateLog (*Cell).settleUpdateProgress (*Cell).updateRecordPath (updateStore).checkUpdateStore (updateStore).writeUpdateStoreRecord
	readUpdateProgressRecord readUpdateStoreBytes
	(*Cell).updateProgressFenceAllows (*Cell).updateFenceAbsent readUpdateStoreBytes updateMaintenanceBytes
	updateProgressEvidence github.com/witwave-ai/witself/internal/localcell/update.ProgressEvidence
	validateUpdateProgressProof github.com/witwave-ai/witself/internal/localcell/update.DecodeProgressEvidence
update_prole_linux.go
	import context crypto/rand encoding/base64 github.com/jackc/pgx/v5/pgconn github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix path/filepath strconv time
	(updateStore).createUpdateProofRole (updateStore).withUpdateProofAdmin
	(updateStore).removeUpdateProofRole (updateStore).withUpdateProofAdmin updateProcessHolds
	(updateStore).waitUpdateMigrationSessions (updateStore).withUpdateProofAdmin
	(updateStore).withUpdateProofAdmin isUpdatePGPermitRole openUpdatePGDir readUpdatePermit updatePGClientConfig updatePGPermitRole x2 updateProcessHolds x2
update_manifest_linux.go
	import bytes context encoding/json encoding/json/v2 errors github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix maps os path/filepath
	updateManifestBytes readManifestBy
	(updateStore).withUpdateLandingNames (updateLanding).recheckUpdateLandTrees x2 (updateStore).updateLandingScope openUpdateLandDir x3 openUpdateLandParents readUpdateLandOldControl x3 readUpdateStoreBytes x3
	(updateStore).publishUpdateManifest (updateLanding).recheckUpdateLandTrees (updateStore).publishUpdateLandingRecord (updateStore).withUpdateLandingNames openUpdateLandDir readUpdateLandOldControl readUpdateStoreBytes x2
	(updateStore).publishUpdateLandingRecord golang.org/x/sys/unix.Renameat openUpdateOwnerRecord publishUpdateRecordTemp
update_reap.go
	import bytes context encoding/json errors github.com/witwave-ai/witself/internal/localcell/update io os path/filepath slices strconv strings
	(updateStore).readUpdateReapFolder os.ReadDir readUpdateStoreFile readUpdateStoreFileLimited updatePlanOperationDigest
	(updateStore).readUpdateReapInventory (*Cell).readUpdateLog (updateStore).canInitializeUpdateJournalNames (updateStore).checkReadUpdateStore x2 (updateStore).readUpdateReapFolder (updateStore).readUpdateReference readUpdateStoreFile (updateStore).readUpdateStageMembers readUpdateHistoryNames
	(updateStore).reapUpdatePreparations (*Cell).settleUpdateLog (updateStore).canInitializeUpdateCounter (updateStore).checkUpdateStore (updateStore).readUpdateReapInventory x2 (updateStore).removeUpdateCounterPending (updateStore).removeUpdateReapMember x2 (updateStore).syncUpdateReapDirectory x2
	(updateStore).removeUpdateCounterPending (updateStore).checkUpdateStore (updateStore).readUpdateReapInventory (updateStore).syncUpdateReapDirectory os.Remove updateOperation
	(updateStore).syncUpdateReapDirectory (updateStore).checkUpdateStore syncDirectory
	(updateStore).removeUpdateReapMember (updateStore).checkUpdateStore (updateStore).readUpdateReapInventory (updateStore).syncUpdateReapDirectory os.Remove updateOperation
	readUpdateHistoryNames os.Open
	removeUpdateReap os.Remove
	syncUpdateReap syncDirectory
update_reference.go
	import bytes context encoding/json errors github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix os path/filepath
	(updateStore).currentUpdateReference (*Cell).readUpdateLog (updateStore).canInitializeUpdateJournalNames (updateStore).checkReadUpdateStore x3 (updateStore).readUpdateReapInventory (updateStore).readUpdateReference github.com/witwave-ai/witself/internal/localcell/update.BindingCommitment readUpdateStoreBytes
	(updateStore).readUpdateReference readUpdateStoreBytes
	(updateStore).updateLandingReference (updateStore).currentUpdateReference github.com/witwave-ai/witself/internal/localcell/update.BindingCommitment
	(updateStore).readUpdateLandingNames (updateLanding).recheckUpdateLandParents (updateLanding).recheckUpdateLandTrees (updateStore).updateLandingReference (updateStore).withUpdateLandingNames openUpdateLandDir readUpdateLandOldControl readUpdateStoreBytes
	(updateStore).publishUpdateReference (updateLanding).recheckUpdateLandTrees x3 clearUpdateReferenceTemps (updateStore).publishUpdateLandingRecord (updateStore).updateLandingReference x3 (updateStore).withUpdateLandingNames openUpdateLandDir x4 readUpdateLandOldControl x3 readUpdateStoreBytes x4
	clearUpdateReferenceTemps golang.org/x/sys/unix.Unlinkat
update_helper_entry_linux.go
	import context os
	DispatchUpdateProcessHelper runUpdateProcessHelper
update_helper_entry_other.go
	import context
update_health_linux.go
	import bytes context github.com/witwave-ai/witself/internal/id github.com/witwave-ai/witself/internal/localcell/update github.com/witwave-ai/witself/internal/localcell/update/port github.com/witwave-ai/witself/internal/localcell/update/probe golang.org/x/sys/unix io os path/filepath time
	(updateStore).exchangeUpdateHealth (*github.com/witwave-ai/witself/internal/localcell/update/probe.UpdateLink).ReceiveAnswer (updateLaunchedProcess).sendUpdateProofGrant updateProcessHolds
	(updateStore).readUpdateHealthBinding (updateStore).readUpdateHealthProgress updateTxnSwitchBinding
	(updateStore).readUpdateHealthProgress (*Cell).readUpdateLog (*Cell).settleUpdateProgress updateTxnScan
	(updateStore).withUpdateHealth (updateStore).appendHeldUpdateEvent x4 (updateStore).checkHeldUpdateProgress (updateStore).exchangeUpdateHealth x2 (updateStore).readUpdateHealthBinding bindUpdateHealthProcesses checkUpdateHealthEndpoint x2 github.com/witwave-ai/witself/internal/localcell/update.ProgramsProgress github.com/witwave-ai/witself/internal/localcell/update/probe.NewSwitchGate github.com/witwave-ai/witself/internal/localcell/update/probe.SwitchGate openUpdatePGDir updateHealthProgress updateOperation
	bindUpdateHealthProcesses checkUpdateHealthProcesses
	buildUpdateHealth github.com/witwave-ai/witself/internal/localcell/update/probe.NewLink
	newUpdateSwitchRound (*updateCommandScope).permitCommandSwitchRelease github.com/witwave-ai/witself/internal/localcell/update/probe.SwitchGate
	updateHealthProgress github.com/witwave-ai/witself/internal/localcell/update.HealthProgress github.com/witwave-ai/witself/internal/localcell/update/probe.ReadLiveEvidence
	updateHealthRole github.com/witwave-ai/witself/internal/localcell/update/probe.Grant github.com/witwave-ai/witself/internal/localcell/update/probe.UpdateLink
	useUpdateSwitchRound github.com/witwave-ai/witself/internal/localcell/update/probe.SwitchGate x2 newUpdateSwitchRound
update_migrate_linux.go
	import context encoding/json errors github.com/witwave-ai/witself/internal/id github.com/witwave-ai/witself/internal/localcell/update math os path/filepath reflect slices time
	(updateStore).appendHeldUpdateEvent (updateStore).appendUpdateProgress (updateStore).updateEventHeld github.com/witwave-ai/witself/internal/localcell/update.ProgressEvidenceKind
	(updateStore).runUpdateMigration (updateStore).appendHeldUpdateEvent (updateStore).createUpdateProofRole (updateStore).proveUpdateMigrationDeparture (updateStore).updateEventHeld x3 github.com/witwave-ai/witself/internal/localcell/update.MeasureMigration github.com/witwave-ai/witself/internal/localcell/update.MigratedProgress
	(updateStore).proveUpdateMigrationDeparture (updateLaunchedProcess).waitUpdateNaturalExit (updateMigrationLine).closeUpdateMigrationLine (updateStore).observeUpdateMigrationExit (updateStore).readUpdateAttempts (updateStore).runUpdateMigrationAttempt (updateStore).updateEventHeld x4 (updateStore).waitUpdateMigrationSessions github.com/witwave-ai/witself/internal/localcell/update.MigrationFirstAttemptDeparted updateOperation
	(updateStore).checkHeldUpdateProgress (updateStore).checkHeldUpdatePrefix (updateStore).readUpdateAttempts (updateStore).updatePrivatePGOrigin updateOperation updatePGPermitRole updateProcessHolds
	(updateStore).checkHeldUpdatePrefix (*Cell).observeUpdateProgress (updateStore).readUpdateEventStart (updateStore).updateEventHeld x2 (updateStore).withUpdateOperation updateTxnScan
	(updateStore).checkUpdateMigrationStart updatePGClientConfig updateProcessHolds
	(updateStore).runUpdateMigrationAttempt (*UpdateHold).takeUpdateMigrationTurn (updateMigrationLine).closeUpdateMigrationLine (updateMigrationLine).receiveUpdateMigrationAnswer (updateLaunchedProcess).sendUpdateMigrationGrant (updateStore).checkHeldUpdateProgress (updateStore).checkUpdateMigrationStart (updateStore).updateEventHeld x2 buildUpdateMigrationOrder openUpdatePGDir updateOperation updateProcessHolds x3
update_prepare_linux.go
	import context errors github.com/witwave-ai/witself/internal/id github.com/witwave-ai/witself/internal/localcell/update github.com/witwave-ai/witself/internal/localcell/update/port time
	(*updateCommandScope).readCommandRoom (*updateCommandScope).approveUpdateBudget (*updateCommandScope).estimateCommandPreparation (updateStore).readUpdateStageClaims updateStageObligations
	(*updateCommandScope).estimateCommandPreparation (*Cell).readUpdateStableOwner (*updateCommandScope).withCommandRead buildUpdatePreparation updateBudgetFenceTime
	(*updateCommandScope).prepareCommandUpdate (*Cell).readUpdateStableOwner (*updateCommandScope).withCommandEffect (*updateStore).publishUpdatePreparation (*updateStore).spendUpdateGeneration (updateStore).currentUpdateReference buildUpdatePreparation x2 github.com/witwave-ai/witself/internal/localcell/update.BindingCommitment
	(*updateCommandScope).openCommandUpdate (*Cell).readUpdateLog (*updateCommandScope).withCommandEffect (*updateStore).openUpdateLog
	(*updateCommandScope).withCommandEffect (*updateCommandScope).answerCommandEffect (*updateCommandScope).withCommandRead
	buildUpdatePreparation (updatePlan).updatePlanBytes (updateStore).updatePreparationRecords github.com/witwave-ai/witself/internal/localcell/update.CustodyIdentifier updatePlanOperationDigest
update_quiesce_linux.go
	import bytes context github.com/witwave-ai/witself/internal/id github.com/witwave-ai/witself/internal/localcell/update
	(*updateCommandScope).appendCommandEvent (updateStore).appendUpdateProgress github.com/witwave-ai/witself/internal/localcell/update.ProgressEvidenceKind newUpdateEventLine
	(*updateCommandScope).beginCommandUpdate (*Cell).readUpdateLog (*updateCommandScope).appendCommandEvent (*updateCommandScope).keptCommandPreparation (*updateCommandScope).withCommandEffect (updateStore).publishUpdateMaintenance
	(*updateCommandScope).quiesceCommandUpdate (*updateCommandScope).answerCommandEffect (*updateCommandScope).appendCommandEvent x4 (*updateCommandScope).keptCommandPreparation (*updateCommandScope).recheckCommandCold (*updateCommandScope).withCommandEffect x2 (updateStore).acknowledgeUpdateMaintenance (updateStore).updatePreparationRecords readUpdateStoreBytes
update_private_pg_linux.go
	import context github.com/witwave-ai/witself/internal/localcell/update maps os reflect slices strconv strings
	(updateStore).updatePrivatePGOrigin (*Cell).processSurvey (*processSurvey).isUpdatePostgres (*processSurvey).look (updateStore).checkUpdateAttemptPreparation x2 (updateStore).withUpdateOperation compareUpdateExitExpectations isUpdatePGPermitRole x2 os.ReadFile readUpdatePermits updateAttemptExpectations updateOperation updatePGPermitRole updateProcessHolds x2 updateTxnScan
	(updateStore).updatePrivatePGLaunchedHere (updateStore).updatePrivatePGOrigin
update_process_linux.go
	import context crypto/sha256 encoding/hex encoding/json github.com/witwave-ai/witself/internal/id github.com/witwave-ai/witself/internal/localcell/update github.com/witwave-ai/witself/internal/localcell/update/probe golang.org/x/sys/unix io os os/exec path/filepath runtime strconv strings syscall time unicode/utf8
	(updateMigrationLine).receiveUpdateMigrationAnswer (*github.com/witwave-ai/witself/internal/localcell/update/probe.UpdateLink).ReceiveMigrationAnswer
	updateMigrationLine github.com/witwave-ai/witself/internal/localcell/update/probe.UpdateLink
	updateMigrationExchange github.com/witwave-ai/witself/internal/localcell/update/probe.Grant
	buildUpdateMigrationOrder github.com/witwave-ai/witself/internal/localcell/update/probe.Grant github.com/witwave-ai/witself/internal/localcell/update/probe.BuildMigrationOrder github.com/witwave-ai/witself/internal/localcell/update/probe.NewLink
	(updateLaunchedProcess).sendUpdateMigrationGrant (*github.com/witwave-ai/witself/internal/localcell/update/probe.UpdateLink).SendMigrationGrant (updateLaunchedProcess).verifyUpdateProofPeer github.com/witwave-ai/witself/internal/localcell/update/probe.Grant github.com/witwave-ai/witself/internal/localcell/update/probe.UpdateLink
	(updateLaunchedProcess).checkUpdateProofEndpoint (*github.com/witwave-ai/witself/internal/localcell/update/probe.UpdateLink).VerifyEndpoint (updateLaunchedProcess).verifyUpdateProofPeer github.com/witwave-ai/witself/internal/localcell/update/probe.UpdateLink
	(updateLaunchedProcess).sendUpdateProofGrant (*github.com/witwave-ai/witself/internal/localcell/update/probe.UpdateLink).SendGrant (updateLaunchedProcess).verifyUpdateProofPeer github.com/witwave-ai/witself/internal/localcell/update/probe.Grant github.com/witwave-ai/witself/internal/localcell/update/probe.UpdateLink
	(updateLaunchedProcess).verifyUpdateProofPeer os.ReadFile
	(updateLaunchedProcess).waitUpdateNaturalExit updateProcessCompletion x4
	(*updateProcessLog).Write (*os.File).Write
	execUpdateProcess syscall.Exec
	launchUpdateProcess (*os.File).Write (updateStore).beginUpdatePermit (updateStore).writeUpdatePermit x2 isUpdatePGPermitRole x2 openUpdateProcessLog os.NewFile updateProcessCompletion x2 updateProcessHolds x6
	openUpdateProcessLog golang.org/x/sys/unix.Openat golang.org/x/sys/unix.Openat2 os.NewFile
	runUpdateProcessHelper (*os.File).Write golang.org/x/sys/unix.Openat2 x2 os.NewFile x2 readUpdatePermit x2
	updateLaunchedProcess updateProcessCompletion
	updateProcessHolds (*UpdateHold).RevalidatePair (updateStore).checkUpdateStore updateOperation
update_record.go
	import bytes context encoding/json errors github.com/witwave-ai/witself/internal/localcell/update io os time
	(*Cell).appendUpdateJournalEntry openPrivateFile syncDirectory writeUpdateJournalLine
	(*Cell).authenticateUpdateInstallation privateDir
	(*Cell).readDerivedUpdateRecord (*Cell).updateRecordPath openServiceRecord
	(*Cell).readUpdateIntent (*Cell).updateIntentPath x2 readJSON
	(*Cell).reconcileUpdateRecord (*Cell).writeUpdateRecord
	(*Cell).updateStep (*Cell).appendUpdateJournalEntry x2 (*Cell).writeUpdateRecord
	(*Cell).writeUpdateRecord (*Cell).updateRecordPath writeAtomic
	openUpdateJournalFile openPrivateFile
	syncUpdateJournalDirectory syncDirectory
	validUpdateSetIdentity github.com/witwave-ai/witself/internal/localcell/update.ValidSet
	writeUpdateJournalBytes (*os.File).Write
	writeUpdateJournalLine writeUpdateJournalBytes
update_remainder_linux.go
	import bytes context errors github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix io os path/filepath
	(updateStore).backOutUpdate (*updateDisposalSession).publishUpdateDisposal (*updateDisposalSession).readUpdateAbortDeparture (*updateDisposalSession).readUpdateDisposal (*updateDisposalSession).settleUpdateDisposal x3 (*updateDisposalSession).settleUpdateRemainder (updatePGDeparture).checkUpdatePGDepartureFinal (updateStore).departUpdatePostgres (updateStore).withUpdateDisposal
	(updateStore).disposeUpdateAbortReserve (*updateDisposalSession).readUpdateAbortDeparture (*updateDisposalSession).readUpdateDisposal (updateStore).checkUpdatePGDeparture (updateStore).disposeUpdateReserve (updateStore).withUpdateDisposal
	(*updateDisposalSession).readUpdateAbortDeparture (*updateCommandScope).readCommandSelection (*Cell).readUpdateLog (updateStore).readUpdateAttempts (updateStore).settleUpdateAbortFacts updateEvidenceObserver
	(*updateDisposalSession).settleUpdateRemainder (*updateDisposalSession).checkDisposalDeparture (*updateDisposalSession).disposalEffect x8 (*updateDisposalSession).disposalHeld (*updateDisposalSession).disposalSourceInPlace x2 (*updateDisposalSession).proveDisposalSource (*updateDisposalSession).readUpdateDisposal golang.org/x/sys/unix.Unlinkat x3 openUpdatePGDir x2 readUpdateRemainderSocket statUpdateDisposal x2 updateRemainderProfileMember x3 walkUpdateDisposal
	readUpdateRemainderSocket readUpdatePGLeftover x2
	readUpdatePGLeftover openUpdateCapacityEntry statUpdateDisposal updatePGStopEntry
	updateRemainderProfileMember statUpdateDisposal
update_reserve_linux.go
	import bytes cmp context encoding/json errors github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix io os path/filepath reflect slices strconv
	(*updateReserveSession).allocateReserveFile (*updateReserveSession).reserveFileBytes golang.org/x/sys/unix.Openat os.NewFile
	(*updateReserveSession).observeReserve (*updateReserveSession).pinReserveFile x2 (*updateReserveSession).reserveFileBytes
	(*updateReserveSession).pinReserveFile (*updateReserveSession).reserveEffect openUpdateCapacityEntry
	(*updateReserveSession).removeReserveFile (*updateReserveSession).reserveEffect x2 (*updateReserveSession).reserveFileBytes golang.org/x/sys/unix.Unlinkat
	(*updateReserveSession).reserveEffect (*updateReserveSession).reserveNamed x2 (updateStore).checkUpdateStore updateOperation x2
	(*updateReserveSession).syncReserveWorking (*os.File).Truncate (*updateReserveSession).reserveEffect x2 openUpdateCapacityEntry
	(updateReserveRecord).valid github.com/witwave-ai/witself/internal/localcell/update.ReserveAllocation
	(updateStore).clearUpdateReserve (*updateReserveSession).removeReserveFile x3 (*updateReserveSession).reserveEffect x3 (*updateReserveSession).syncReserveWorking (updateStore).withUpdateReserve golang.org/x/sys/unix.Unlinkat
	(updateStore).createUpdateReserve (*updateReserveSession).allocateReserveFile (*updateReserveSession).reserveEffect (updateStore).withUpdateReserve github.com/witwave-ai/witself/internal/localcell/update.ReserveAllocation golang.org/x/sys/unix.Mkdirat openUpdateCapacityEntry publishUpdateReserveRecord readUpdateStoreBytes updateOperation
	(updateStore).disposeUpdateReserve (updateStore).clearUpdateReserve
	(updateStore).inspectUpdateReserve (updateStore).withUpdateReserve
	(updateStore).readUpdateReserve (updateStore).withUpdateReserve
	(updateStore).releaseUpdateReserve (updateStore).clearUpdateReserve
	(updateStore).shrinkUpdateReserve (*updateReserveSession).syncReserveWorking (updateStore).withUpdateReserve updateOperation x2
	(updateStore).withUpdateReserve (updateStore).useUpdateReserve (updateStore).withUpdateOperation
	(updateStore).useUpdateReserve (*updateReserveSession).observeReserve (*updateReserveSession).reserveEffect x2 (*updateReserveSession).reserveNamed x2 (updateStore).checkUpdateStore (updateStore).readUpdatePreparationSet openUpdateCapacityEntry updateOperation updateReserveVolume
update_selector.go
	import github.com/witwave-ai/witself/internal/localcell/update math
	updateTxnSelectObserved github.com/witwave-ai/witself/internal/localcell/update.BindingCommitment updateTxnSwitchBinding
update_settle_linux.go
	import context github.com/witwave-ai/witself/internal/localcell/update github.com/witwave-ai/witself/internal/localcell/update/port
	(*updateCommandScope).finishCommandUpdate (*Cell).readUpdateOpening (*updateCommandScope).observeCommandPhysical (updateStore).advanceUpdateTerminal (updateStore).disposeUpdateReserve github.com/witwave-ai/witself/internal/localcell/update.NextUpdateStep updateOperation
	(*updateCommandScope).settleCommandUpdate (*updateCommandScope).finishCommandUpdate (*updateCommandScope).withCommandRead
update_sql_history_linux.go
	import context github.com/witwave-ai/witself/internal/localcell/update
update_sql_linux.go
	import context crypto/sha256 encoding/base32 encoding/json errors github.com/jackc/pgx/v5 github.com/jackc/pgx/v5/pgconn github.com/jackc/pgx/v5/pgtype github.com/witwave-ai/witself/internal/localcell/update github.com/witwave-ai/witself/internal/store golang.org/x/sys/unix os path/filepath strconv
	(updateStore).checkUpdateSQLShutdown updateProcessHolds
	(updateStore).recordUpdateSQL (updateStore).readUpdatePreparationSet openUpdatePGDir updatePGClientConfig updateProcessHolds
	observeUpdateSQL updateSQLPrincipals
	verifyUpdateSQLCatalog github.com/witwave-ai/witself/internal/store.VerifySyncPrincipalCatalog installerMigratorCatalogSQL installerOwnerCatalogSQL installerStartupGrantsSQL
update_stage_port_linux.go
	import context github.com/witwave-ai/witself/internal/id github.com/witwave-ai/witself/internal/localcell/update
	(*updateCommandScope).advanceCommandStageTicket (*updateCommandScope).withCommandRead (updateStore).advanceUpdateStageTicket
	(*updateCommandScope).consumeCommandStageClaim (*updateCommandScope).withCommandRead (updateStore).consumeUpdateStageClaim
	(*updateCommandScope).issueCommandStageTicket (*updateCommandScope).withCommandRead (updateStore).writeUpdateStageTicket
	(*updateCommandScope).settleCommandStageTicket (*updateCommandScope).withCommandRead (updateStore).settleUpdateStageTicket
	(*updateCommandScope).sweepCommandStageRecord (*updateCommandScope).withCommandRead (updateStore).sweepUpdateStageTemporary
	(*updateCommandScope).writeCommandStageClaim (*updateCommandScope).withCommandRead (updateStore).writeUpdateStageClaim
update_start_hold_linux.go
	import context github.com/witwave-ai/witself/internal/localcell/lockfile github.com/witwave-ai/witself/internal/localcell/update/port
	(*Cell).WithStartingUpdate (*Cell).withUpdateStore (*startingUpdateHold).RevalidateHostSession (*startingUpdateHold).RevalidateInstallation (*updateCommandScope).normalizeCommandOpening x2 (*updateCommandScope).backOutCommandAbort x2 (*updateCommandScope).decideCommandAbort x2 (*updateCommandScope).readCommandPhysical x2 (*updateCommandScope).readCommandPrefix x2 (*updateCommandScope).readCommandSwitch x2 (*updateCommandScope).readCommandTargetVersions x2 (*updateCommandScope).releaseCommandAbort x2 (*updateCommandScope).settleCommandUpdate x2 (*updateCommandScope).forwardCommandUpdate x2 (*updateCommandScope).useCommandTarget x2
	(*startingUpdateHold).RevalidateHostSession (*github.com/witwave-ai/witself/internal/localcell/lockfile.Guard).RevalidateAt
	(*startingUpdateHold).RevalidateInstallation (*github.com/witwave-ai/witself/internal/localcell/lockfile.Guard).RevalidateAt
update_store.go
	import bytes context encoding/json errors github.com/witwave-ai/witself/internal/id github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix io math os path/filepath reflect strconv strings time
	(updateStore).canInitializeUpdateCounter (updateStore).canInitializeUpdateJournalNames os.ReadDir
	(updateStore).canInitializeUpdateJournalNames os.ReadDir
	(updateStore).updateLandingScope (updateStore).checkUpdateStore github.com/witwave-ai/witself/internal/localcell/update.ReadMoveTicket readUpdateStoreBytes x2
	(updateStore).checkReadUpdateStore (*startingUpdateHold).RevalidateInstallation (updateColdSource).checkUpdateColdHolds (updateInstallationHold).RevalidateInstallation (updateStore).checkStartingHold newUpdateStore privateDir updateOperation
	(updateStore).checkUpdateSQLRecord readUpdatePermit readUpdateStoreBytes x2 updatePGPermitRole updateSQLPrincipals
	(updateStore).checkUpdateStore (updateStore).checkReadUpdateStore
	(updateStore).underUpdateColdSource (updateStore).checkStartingHold
	(updateStore).landUpdateData (updateStore).updateLandingScope runUpdateLanding
	(*updateStore).publishUpdatePreparation (updateStore).checkUpdateStore x3 (updateStore).readUpdatePreparationSet (updateStore).updatePreparationRecords os.Mkdir publishUpdatePrivateRecord readUpdateStoreBytes syncDirectory x2 updateOperation
	(*updateStore).spendUpdateGeneration (updateStore).canInitializeUpdateCounter (updateStore).checkUpdateStore x3 (updateStore).writeUpdateStoreRecord x2 privateDir x2 readUpdateStoreBytes syncDirectory updateOperation
	(updateStore).ensureUpdateStoreRecord (updateStore).checkUpdateStore x3 (updateStore).writeUpdateStoreRecord privateDir readUpdateStoreBytes x2 syncDirectory updateOperation
	(updateStore).readUpdateDisposalProgress (*Cell).observeUpdateProgressPrefix (*Cell).readUpdateLog (updateStore).checkUpdateStore (updateStore).readUpdatePreparationSet
	(updateStore).readUpdateDisposalRecords (updateStore).readUpdateDisposalProgress readUpdateDisposalRecord updateDisposalRecordBytes
	(updateStore).recordUpdateAbort (*UpdateHold).withdrawUpdatePublication (updateStore).readUpdateDisposalProgress (updateStore).withUpdateOperation (updateStore).writeUpdateDisposalRecord updateAbortFor
	(updateStore).writeUpdateDisposalRecord (updateStore).saveUpdatePrivateRecord updateDisposalRecordBytes
	(updateStore).syncUpdateDisposalRecord (updateStore).saveUpdatePrivateRecord updateDisposalRecordBytes
	(updateStore).saveUpdatePrivateRecord golang.org/x/sys/unix.Unlinkat openUpdateCapacityEntry publishUpdatePrivateRecord readUpdateStoreFile x3 updateProcessHolds x3
	(updateStore).withUpdateOperation (updateStore).checkUpdateStore openUpdateCapacityEntry x3 privateDir x2
	(updateStore).useUpdateSQL (updateStore).withUpdateOperation golang.org/x/sys/unix.Unlinkat isUpdatePGPermitRole publishUpdatePrivateRecord readUpdatePermit readUpdateStoreBytes x2 updateOperation updateProcessHolds
	(updateStore).writeUpdateStoreRecord (updateStore).checkUpdateStore privateDir readUpdateStoreBytes x2 syncDirectory x2 updateOperation writeAtomicRecord
	(*updateCopySession).writeUpdateCopyWitness (*os.File).Write
	newUpdateStore (*Cell).readUpdateStableOwner
	syncUpdateStoreDirectory syncDirectory
	publishUpdateReserveRecord publishUpdatePrivateRecord
	publishUpdatePrivateRecord golang.org/x/sys/unix.Renameat2 publishUpdateRecordTemp
	publishUpdateRecordTemp (*os.File).Write createPrivateTemp os.OpenFile
	(updateStore).observeUpdatePreparation (updateStore).checkUpdateStore x3 (updateStore).readUpdatePreparationSet os.ReadDir privateDir readUpdateStoreBytes readUpdateStoreFileLimited syncDirectory updateOperation
	(updateStore).readUpdatePreparationSet readUpdateStoreBytes
	readUpdateStoreBytes readUpdateStoreFile
	readUpdateStoreFile readUpdateStoreFileLimited
	readUpdateStoreFileLimited openPrivateReader openRegularBy
	readUpdateDisposalRecord readUpdateStoreBytes
update_switch_port_linux.go
	import context github.com/witwave-ai/witself/internal/localcell/update github.com/witwave-ai/witself/internal/localcell/update/port sync/atomic
	(*updateCommandScope).checkCommandSwitchSource (*updateCommandScope).keptCommandCold (updateStore).checkUpdateColdBeforeSwitch
	(*updateCommandScope).completeCommandSwitchRound (*updateCommandScope).appendCommandSwitchCommit x2 (*updateCommandScope).checkCommandSwitchSource x2 (*updateCommandScope).permitCommandSwitchRelease x2 (updateStore).readUpdateForwardBudgetRoom x2 github.com/witwave-ai/witself/internal/localcell/update.BindingCommitment
	(*updateCommandScope).permitCommandSwitchRelease (updateStore).readUpdateHealthProgress
	(*updateCommandScope).proveCommandCandidate (*Cell).readUpdateLog (*Cell).settleUpdateProgress (*updateCommandScope).completeCommandSwitchRound (*updateCommandScope).permitCommandSwitchRelease (*updateCommandScope).readCommandCopyEvent (*updateCommandScope).withCommandRead (updateStore).withUpdateHealth useUpdateSwitchRound
update_target_linux.go
	import context crypto/sha256 encoding/hex github.com/witwave-ai/witself/internal/localcell/update/port golang.org/x/sys/unix io path/filepath
	(*updateCommandScope).useCommandTarget (*updateCommandScope).withCommandRead (updateStore).underUpdateTarget
	(updateStore).withUpdateTargetPostgres openUpdateCapacityEntry updateProcessHolds x2
update_ticket_linux.go
	import context encoding/hex errors github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix maps os reflect slices strconv
	(updateStore).prepareUpdateMoveTicket (updateStore).prepareUpdateMoveTicketAt (updateStore).withUpdateOperation updateProcessHolds x2
	(updateStore).prepareUpdateMoveTicketAt (*Cell).updateProgressFenceAllows (updateLanding).observeUpdateLand (updateStore).checkExistingUpdateMoveTicket (updateStore).proveUpdateTicket (updateStore).saveUpdatePrivateRecord digestUpdateLandTree x3 github.com/witwave-ai/witself/internal/localcell/update.ReadMoveTicket openUpdateLandDir x2 openUpdateLandParents readUpdateLandOldControl readUpdateStoreBytes updateProcessHolds
	(updateStore).checkExistingUpdateMoveTicket (updateStore).readUpdateTicketProgress
	(updateStore).readPhysicalUpdateMoveTicket (*updateCopySession).readCopyMember github.com/witwave-ai/witself/internal/localcell/update.ReadMoveTicket
	(updateStore).proveUpdateTicket (updateStore).proveUpdateTicketData (updateStore).readUpdateFinalSQL (updateStore).readUpdateTicketProgress readUpdateCustody readUpdatePermits updateProcessHolds updateTicketSQLTargetMatches x2 walkUpdateTree
	(updateStore).readUpdateTicketProgress (*Cell).readUpdateLog (*Cell).settleUpdateProgress (updateStore).readUpdatePreparationSet checkUpdateTicketProgress
	checkUpdateTicketProgress updateTxnScan
	(*updateCopySession).readUpdateTicketInventory (*updateCopySession).readCopyInventory updateTicketWitnessMatches
	(updateStore).proveUpdateTicketData (*Cell).verifyUpdateTicketCold (*updateCopySession).compareCopyTree (*updateCopySession).readUpdateTicketInventory (updateStore).withUpdateTargetPostgres digestUpdateLandTree readUpdateLandOldControl
	checkUpdateMoveTicketEvidence updateTicketWitnessMatches
	readUpdateLandOldControl (*updateCopySession).readCopyMember
update_terminal.go
	import bytes context encoding/json errors github.com/witwave-ai/witself/internal/localcell/update os time
	(updateStore).advanceUpdateTerminal (*Cell).closeUpdateLog (*Cell).observeUpdateProgressPrefix (*Cell).readUpdateLog (*Cell).settleUpdateLog (*Cell).updateFenceAbsent (updateStore).checkUpdateMaintenancePreparation (updateStore).checkUpdateStore x3 (updateStore).publishUpdateMaintenance (updateStore).settleUpdateStoreRecord (updateStore).writeUpdateStoreRecord readUpdateStoreBytes x3 readUpdateTerminal removePrivateFile syncDirectory updateMaintenanceBytes updateOperation
	(updateTerminalRecord).logSuffix updateTerminalLine
	readUpdateTerminal readUpdateProgressRecord
update_transaction.go
	import fmt github.com/witwave-ai/witself/internal/localcell/update math
	updateTxnEvaluate updateTxnScan updateTxnSelect
	updateTxnSourceBindingMatches github.com/witwave-ai/witself/internal/localcell/update.BindingCommitment
update_versions_linux.go
	import context crypto/sha256 encoding/hex golang.org/x/sys/unix io os strings syscall unicode/utf8
	(updateStore).readUpdateTargetVersions (*Cell).readUpdateLog (updateStore).measureTargetVersions (updateStore).readUpdatePreparationSet (updateStore).readUpdateTicketProgress compareUpdateExitExpectations readUpdatePermits updateAttemptExpectations
	(updateStore).measureTargetVersions openUpdateCapacityEntry updateProcessHolds x2
update_witness_linux.go
	import bytes context encoding/hex encoding/json github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix io math os reflect strconv strings
	(*updateCopySession).compareAdmittedCopyMembers (*updateCopySession).compareCopyMember
	(*updateCopySession).compareCopyMember (*updateCopySession).withCopyMember
	(*updateCopySession).copyWitnessBytes github.com/witwave-ai/witself/internal/localcell/update.CustodyIdentifier
	(*updateCopySession).readCopyInventory (*updateCopySession).readCopyMember
	(*updateCopySession).readCopyManifest (*updateCopySession).readCopyMember
	(*updateCopySession).readCopyMember (*updateCopySession).withCopyMember
	(*updateCopySession).readCopyWitness (*updateCopySession).readCopyMember x2
	(*updateCopySession).readWitnessedCopy (*updateCopySession).readCopyInventory
	(*updateCopySession).withCopyMember openUpdateCapacityEntry
	(updateStore).publishUpdateCopyWitness (*updateCopySession).admitCopyEffects (*updateCopySession).compareAdmittedCopyMembers (*updateCopySession).compareCopyTree x2 (*updateCopySession).readCopyInventory (updateStore).readUpdatePreparationSet (updateStore).withUpdateCopyReader updateOperation
	(updateStore).verifyWitnessedBytes (*updateCopySession).compareCopyTree (updateStore).withUpdateCopyReader
update_mark.go
	import context errors github.com/witwave-ai/witself/internal/localcell/update os path/filepath
	(*Cell).readUpdateMark github.com/witwave-ai/witself/internal/localcell/update.ReadMoveTicket openPrivateReader privateDir readRegular
update_status_linux.go
	import context errors github.com/witwave-ai/witself/internal/localcell/update github.com/witwave-ai/witself/internal/localcell/update/port os path/filepath strings
	(*Cell).ReadUpdateStatus (*Cell).readUpdateStatusOnce
	(*Cell).readUpdateStatusOnce (*Cell).readUpdateLog x2 (*Cell).readUpdateMark (*Cell).readUpdateStatusRecords (*Cell).sameUpdateEvidenceLog (*Cell).updateFenceAbsent
	(*Cell).readUpdateStatusRecords judgeCommandSwitch (*Cell).observeUpdateEvidence (*Cell).observeUpdateProgressPrefix (*Cell).readUpdateEvidenceScope (*Cell).updateStatusServer (updateStore).readCommandSwitchPreparation commandSwitch x2 readUpdateTerminal updateStatusPhase x2 updateSwitchLater x2
	(*Cell).updateStatusServer isUpdatePGPermitRole readUpdatePermits
update_writer.go
	import bytes context crypto/sha256 errors github.com/witwave-ai/witself/internal/localcell/update os
	(*Cell).AdmitServiceRegistration (*Cell).updateLineAllows
	(*Cell).OrdinaryWriterAdvice (*Cell).updateLineAllows
	(*Cell).RemovalAllows (*Cell).RemovalBegun (*Cell).updateLineAllows
	(*Cell).RemovalBegun (*Cell).readUpdateMark
	(*Cell).settleUpdateJournalClosure openRegularWriter
	(*Cell).updateLineAllows (*Cell).settleUpdateJournalClosure
update_recovery_source_linux.go
	import bytes context encoding/json errors github.com/witwave-ai/witself/internal/localcell/update golang.org/x/sys/unix os reflect
	(*updateCommandScope).readUpdateRecoverySource (*updateCommandScope).withCommandRead (*updateDisposalSession).observeUpdateRecoverySource (updateStore).withUpdateOperation
	(*updateDisposalSession).observeUpdateRecoverySource (*Cell).observeUpdateStoppedProcesses (*updateDisposalSession).disposalHeld x2 (*updateDisposalSession).observeUpdateRecoveryBeforeCommit (*updateDisposalSession).observeUpdateRecoveryCommitted (updateStore).readUpdatePreparationSet readUpdateTerminal
	(*updateDisposalSession).observeUpdateRecoveryBeforeCommit (*updateDisposalSession).disposalHeld (*updateDisposalSession).proveDisposalSource (*updateDisposalSession).recheckDisposalSource statUpdateDisposal x6
	(*updateDisposalSession).observeUpdateRecoveryCommitted (*updateCopySession).readCopyMember (*updateDisposalSession).compareUpdateRecoveryWitness (*updateDisposalSession).disposalHeld (*updateDisposalSession).observeUpdateRecoveryTicket openUpdateLandDir x3 statUpdateDisposal x3
	(*updateDisposalSession).compareUpdateRecoveryWitness (*updateCopySession).compareCopyTree (*updateCopySession).readCopyInventory (*updateCopySession).readCopyMember x2 digestUpdateLandTree readUpdateLandOldControl x2
	(*updateDisposalSession).observeUpdateRecoveryTicket (updateLanding).observeUpdateLand (updateLanding).recheckUpdateLandParents (updateLanding).recheckUpdateLandTrees x2 (updateStore).updateLandingScope digestUpdateLandTree x2 github.com/witwave-ai/witself/internal/localcell/update.ReadMoveTicket openUpdateLandDir openUpdateLandParents readUpdateLandOldControl readUpdateStoreBytes
`
