"""Enrollment proof inventory. A pending row names its missing reachability control."""

import platform


A = "internal/daemon/adhoclease/"
D = "internal/daemon/dispatch/admissionstore/"
SCOPE = "internal/daemon/sqliteuri/uri.go"
LOCK = A + "enrollmentlock/lock_unix.go"
CHILD = "internal/cli/adhoc_enroll_process_test.go"
WAL = "TestAdhocEnrollConcurrentWALRecovery"
DISPATCH = "TestAdhocDispatchRecoveryRace"
OWNER = "TestAdhocEnrollHealthyBypassesOwnerInfrastructure"
READ = "TestAdhocEnrollReadOnlyDisposition"
HANDOFF = "TestAdhocEnrollmentBootstrapOwnerHandoff"
PRE = "TestAdhocEnrollmentPreDatabaseOwner"
PUB = "TestAdhocEnrollContinuityPublicationOwnerWait"
ROTATE = "TestAdhocEnrollRotateRaces"
WITNESS = "TestAdhocEnrollOwnedDescriptor"


# A child panic that follows from the mutation itself, after the parent has
# reported the attested witness; fault_matrix.py accepts only this one.
CHILD_PANIC = {
    "filesystem-G": "unexpected barrier release token",
    "boot-namespace-N": "namespace witness missed probe error",
}


def register(add):
    base_add = add

    def add(id, *fields):
        base_add(id, *fields, child_panic=CHILD_PANIC.get(id, ""))

    def ordinary(id, file, before, after, test, witness, role, realm="local"):
        add(id, "enrollment-overlay", file, before, after, test, witness, role, realm)

    def wal(id, file, before, after, test, witness, role, realm="local"):
        add(id, "enrollment-wal", file, before, after, test, witness, role, realm)

    def silence(id, file, call, test, event, role, realm="local", witness=None):
        after = "if false { " + call + " }"
        if call.startswith("{") and call.endswith("}"):
            after = "{if false "+call+"}"
        elif call.startswith("\n"):
            after = "\n if false { "+call.strip()+" }"
        wal(id, file, call, after, test,
            witness or f"want='{event}'", role, realm)

    def guard(id, file, condition, test, witness, role, realm="local"):
        wal(id, file, condition, condition.replace("if ", "if false && ", 1),
            test, witness, role, realm)

    for placement, stages in {
        "enroll": ("enrolling", "before_genesis_commit", "database_commit", "finalized"),
        "rotate": ("prepared", "database_commit", "finalized"),
    }.items():
        earliest = "GO_WEFT_ENROLL_FAULT_SECOND"
        for stage in stages:
            before = 'os.Getenv("GO_WEFT_ENROLL_FAULT") == stage'
            ordinary(f"continuity-{placement}-{stage}", A+"continuity.go", before,
                     before+f' && !(stage == "{stage}" && os.Getenv("{earliest}") {"==" if placement == "enroll" else "!="} "")',
                     f"TestAdhocEnrollCrashMatrices/{placement}/{stage}",
                     f"did not reach durability boundary {stage}", placement)
    before = 'os.Getenv("GO_WEFT_ENROLL_FAULT_SECOND") != "1" || enrollmentFaultCount == 2'
    ordinary("continuity-premature-rotation", A+"continuity.go", before,
             before.replace("== 2", "== 1"), "TestAdhocEnrollCrashMatrices/rotate/finalized",
             "durability occurrence", "rotate")
    for stage in ("key_sync", "directory_sync"):
        for placement in ("enroll", "rotate"):
            before = f'os.Getenv("GO_WEFT_ENROLL_KEY_FAULT") == "{stage}"'
            ordinary(f"key-{placement}-{stage}", A+"issuer.go", before, before+" && false",
                     f"TestAdhocEnrollKeyCrashMatrix/{placement}/{stage}",
                     "key durability boundary not reached", placement)
    for stage, file in (("journal_created", D+"adhoc_enroll.go"),
                        ("identity_uncommitted", D+"store.go"),
                        ("identity_committed", D+"adhoc_enroll.go"),
                        ("directory_allocated", A+"enroll.go")):
        before = f'.Getenv("GO_WEFT_ENROLL_INIT_FAULT") == "{stage}" {{'
        ordinary("initialize-"+stage, file, before, before.replace(" {", " && false {"),
                 "TestAdhocEnrollInitializationCrashMatrix/"+stage,
                 "initialization boundary not reached before publication", stage)
    for hook, file, before, witness in (
        ("hold", A+"continuity_unix.go", '\n\tif enrollmentScope.EnrollmentScenarioIs("lazy_owner_hold")', "native lock readiness not reached"),
        ("wait", LOCK, '.EnrollmentScenarioIs("lazy_owner_wait")', "second process did not reach retained native lock"),
    ):
        for ordering in ("enroll-first", "lazy-first"):
            ordinary("lazy-"+hook+"-"+ordering, file, before, before+" && false",
                     "TestAdhocEnrollConcurrentLazyOwner/"+ordering, witness, ordering)
    before = '\n\tif sqliteuri.EnrollmentScenarioIs("journal_swap")'
    ordinary("journal-swap", A+"enroll.go", before,
             before+' && false', "TestAdhocEnrollRotationHandoffPinsJournal",
             "adhoc_reference_journal_rollback", "rotate")
    witness_gate = '.EnrollmentScenarioIs("foreign_witness")'
    ordinary("foreign-witness", A+"gate_unix.go", witness_gate, witness_gate+" && false",
             WITNESS, "adhoc_reference_journal_rollback", "selected witness")
    ordinary("witness-unconditional", A+"gate_unix.go", 'if enrollmentScope'+witness_gate+' &&', 'if (enrollmentScope'+witness_gate+' || true) &&',
             WITNESS, "adhoc_reference_journal_rollback", "zero selection (healthy repeat)")
    ordinary("scope-parent", SCOPE, "if err != nil || parent != os.Getppid() {",
             "if err != nil || parent == -1 {", WITNESS+"/selection_is_per_launch",
             "nested enrollment retained a fault", "nested re-exec")
    for hook, file, before, after, test, witness in (
        ("hold", A+"continuity.go", 'stage == "finalized" {', 'stage == "finalized" && false {', ROTATE, "fixture durability boundary not reached"),
        ("waiting", A+"continuity_unix.go", 'p+".waiting", []byte("waiting")', 'p+".ignored-wait", []byte("waiting")', ROTATE, "second rotation did not reach lock contention"),
        ("acquired", A+"continuity_unix.go", '\n\t\tif e := os.WriteFile(p+".acquired", []byte("acquired")', '\n\t\tif e := os.WriteFile(p+".ignored-acquire", []byte("acquired")', ROTATE+"/acquired_marker", "rotation did not record native acquisition"),
    ):
        ordinary("rotation-"+hook, file, before, after, test, witness, hook)
    for action in ("provision", "acquire", "sync"):
        before = f'\n\t\tpanic("healthy root reached owner infrastructure: {action}")'
        ordinary("healthy-"+action, LOCK, before, before.replace("panic(", "if false { panic(")+" }",
                 OWNER+"/"+action, action+' proof did not panic', action)
    for id, file in (("authority", A+"store.go"), ("admission", D+"db.go")):
        before = 'panic("healthy enrollment constructed writable authority plumbing")'
        if id == "admission":
            before = "\n\t\t"+before
        ordinary("writer-"+id, file, before, before.replace("panic(", "if false { panic(")+" }",
                 READ+"/"+id+"_writer", id+"_writer proof did not panic", id)
    for site, file in (("recorded_authority_root", D+"adhoc_config.go"),
                       ("adhoc_config_mode", D+"adhoc_config.go"),
                       ("enrollment_reader", A+"enroll.go"),
                       ("open_existing_issuer", A+"issuer_context.go")):
        before = f'enrollmentObservedOpen("{site}", "sqlite",'
        ordinary("open-"+site, file, before, 'sql.Open("sqlite",', READ+"/open_sites", "missing read-only site "+site, site)
    for id, value in (("mode", "mode=ro"), ("query_only", "query_only(1)"), ("busy_timeout", "busy_timeout(0)")):
        before = f'.Contains(dsn, "{value}")'
        ordinary("dsn-"+id, D+"adhoc_config.go", before, before.replace(value, "") ,
                 READ+"/dsn_"+id, "dsn proof did not panic", id)
    for file, label in ((D+"adhoc_config.go", "admission"), (A+"issuer_context.go", "authority")):
        before = 'panic("healthy enrollment attempted SQL execution")'
        # The enroll CLI loop in READ reaches only the authority guard, so the
        # admission guard has its own direct control, admission_exec_db.
        ordinary("sql-exec-"+label, file, before, "return nil,nil",
                 READ+"/"+label+"_exec_db",
                 ("dsn" if label == "admission" else "authority_sql")+" proof did not panic",
                 label)
    for where, file, call in (("start", CHILD, ".NaturalStart()"), ("exit", CHILD, ".NaturalEnd(0)"),
                              ("explicit-exit", "internal/cli/command_exit.go", ".NaturalEnd(code)")):
        test = "TestAdhocEnrollmentNaturalRecorderOverlay"
        explicit = where != "exit"
        ordinary("recorder-"+where, file, call, ".NaturalEnd(91)",
                 test+"/explicit_exit" if explicit else test,
                 "missing natural recorder explicit-exit lifecycle" if explicit else "missing natural recorder lifecycle", where)

    def boot(id, file, call, test, event, role, realm="local", witness=None):
        silence("boot-"+id, file, call, WAL+"/"+test, event, role, realm, witness)

    boot("I", D+"db.go", '''enrollmentBootstrapSignal('I', sqliteuri.EnrollmentWALEnv(os.Getenv, "GO_WEFT_BOOT_MODE", "wal_bootstrap")!="busy" && sqliteuri.EnrollmentWALEnv(os.Getenv, "GO_WEFT_BOOT_MODE", "wal_bootstrap")!="healthy")''', "read_before_commit", "I", "empty loser")
    boot("K", D+"db.go", "enrollmentBootstrapSignal('K',true)", "atomic_probe", "K", "atomic creator")
    boot("J", D+"db.go", "enrollmentBootstrapSignal('J',true)", "combined_recovery_chain", "J", "combined loser")
    boot("E", D+"adhoc_config.go", "enrollmentBootstrapSignal('E',true)", "read_before_commit", "E", "empty loser")
    boot("P", D+"adhoc_config.go", "enrollmentBootstrapSignal('P',true)", "atomic_probe", "P", "atomic loser")
    boot("B", D+"adhoc_config.go", "enrollmentBootstrapSignal('B',false)", "initial_probe_busy", "B", "busy loser")
    boot("R", D+"adhoc_config.go", "enrollmentBootstrapSignal('R',false)", "base_busy_recovery", "R", "SQLITE_BUSY_RECOVERY loser")
    boot("foreign-E", D+"adhoc_owner.go", "enrollmentBootstrapSignal('E',true)", "foreign_writer_recheck", "E", "foreign loser")
    boot("A", D+"adhoc_enroll.go", "enrollmentBootstrapSignal('A',true)", "combined_recovery_chain", "A", "combined creator")
    boot("F", D+"adhoc_enroll.go", "enrollmentBootstrapSignal('F',true)", "initial_probe_busy", "F", "busy loser")
    boot("W", "internal/sqliteguard/snapshot.go", "sqliteuri.EnrollmentBarrierWrite('W')", "initial_probe_busy", "W", "busy creator")
    boot("L", LOCK, "{enrollmentOwnerPipes.EnrollmentBarrierWrite('L')}", "read_before_commit", "L", "empty loser")
    boot("T", A+"source_preparation.go", "enrollmentPreparationSignal('T')", "preparation_busy_kind", "T", "preparing creator")
    boot("S", A+"enroll.go", "enrollmentPreparationSignal('S')", "filesystem_busy_kind", "S", "filesystem creator")
    boot("filesystem-g", A+"source_preparation.go", "write('g')", "filesystem_busy_kind", "g", "filesystem creator")
    wal("filesystem-G", A+"source_preparation.go", "read('G')", "read('S')",
        WAL+"/filesystem_busy_kind", "want='g'", "filesystem creator")
    boot("receipt-W", A+"store.go", "enrollmentOwnerWindowSignal('W',true)", "window_A_receipt_writer", "W", "receipt creator")
    boot("receipt-P", A+"source_preparation.go", "enrollmentOwnerWindowSignal('P',true)", "window_B_receipt_before_directory", "P", "pending creator")
    boot("receipt-X", A+"store.go", "enrollmentOwnerWindowSignal('X',false)", "base_receipt_writer", "X", "receipt loser")
    boot("receipt-R", A+"enroll.go", "enrollmentOwnerWindowSignal('R',false)", "base_receipt_pending", "R", "pending loser")
    boot("namespace-N", D+"adhoc_owner.go", '\n enrollmentBootstrapSignal(\'N\',true)', "absent_then_wal_namespace_busy", "N", "namespace loser")
    boot("namespace-pair-N", D+"adhoc_owner.go", '{enrollmentBootstrapSignal(\'N\',true)}', "namespace_pair_appears", "N", "pair-race loser")
    boot("namespace-B", D+"adhoc_config.go", "enrollmentBootstrapSignal('B',false)", "absent_then_wal_namespace_busy", "B", "namespace loser")
    scope = 'enrollmentOwnerPipes.EnrollmentWALEnv(os.Getenv, "GO_WEFT_BOOT_MODE", "wal_bootstrap")'
    guard("namespace-L", LOCK, 'if ('+scope+'=="owner_receipt" || '+scope+'=="owner_pending" || '+scope+'=="preparation" ||',
          WAL+"/namespace_owner_deadline", "want native O wait L", "namespace loser")
    boot("namespace-Q", D+"adhoc_owner.go", "enrollmentBootstrapSignal('Q',false)", "absent_then_wal_namespace_busy", "Q", "namespace loser")
    guard("namespace-before-owner", D+"adhoc_config.go", "if enrollmentNamespaceLoser()", WAL+"/proof_namespace",
          "WAL namespace proof did not panic", "namespace direct")

    for id, file, event, mode, role in (
        ("K", D+"db.go", "K", "handoff", "creator"), ("J", D+"db.go", "J", "handoff", "loser"),
        ("E", D+"adhoc_bootstrap.go", "E", "", "loser"), ("P", A+"source_preparation.go", "P", "handoff", "creator"),
        ("L", LOCK, "L", "handoff", "loser"),
    ):
        call = f"sqliteuri.EnrollmentBarrierWrite('{event}')"
        if event == "L":
            call = "enrollmentOwnerPipes.EnrollmentBarrierWrite('L')"
        test = HANDOFF+("/native_wait" if event == "L" else "/converges")
        if event in ("K", "J", "P", "L"):
            pkg = "sqliteuri" if file != LOCK else "enrollmentOwnerPipes"
            lookup = pkg + '.EnrollmentWALEnv(os.Getenv, "GO_WEFT_BOOT_MODE", "wal_handoff", "wal_pre_database")'
            anchor = f'if {lookup}=="{mode}" && '
            role_lookup = pkg + '.EnrollmentWALEnv(os.Getenv, "GO_WEFT_BOOT_ROLE", "wal_handoff", "wal_pre_database")'
            anchor += f'{role_lookup}=="{role}"'
            guard("handoff-"+id, file, anchor, test, f"want='{event}'", role)
        else:
            silence("handoff-"+id, file, call, test, event, role)
    for event, mode, file in (("N", "before_directory", D+"adhoc_owner.go"), ("M", "after_directory", D+"adhoc_owner.go"),
                              ("F", "after_file", LOCK), ("A", "after_anchor", LOCK)):
        pkg = "enrollmentOwnerPipes" if file == LOCK else "walScope"
        lookup = pkg + '.EnrollmentWALEnv(os.Getenv, "GO_WEFT_BOOT_MODE", "wal_handoff", "wal_pre_database")'
        role_lookup = pkg + '.EnrollmentWALEnv(os.Getenv, "GO_WEFT_BOOT_ROLE", "wal_handoff", "wal_pre_database")'
        event_owner = "enrollmentOwnerPipes" if file == LOCK else "sqliteuri"
        anchor = f'if {lookup}=="{mode}" && {role_lookup}=="creator"'
        guard("pre-"+event, file, anchor+f" {{{event_owner}.EnrollmentBarrierWrite('{event}')", PRE+"/"+mode+"/present=false",
              f"want='{event}'", "creator")
        lock_lookup = 'enrollmentOwnerPipes.EnrollmentWALEnv(os.Getenv, "GO_WEFT_BOOT_MODE", "wal_handoff", "wal_pre_database")'
        role_lookup = 'enrollmentOwnerPipes.EnrollmentWALEnv(os.Getenv, "GO_WEFT_BOOT_ROLE", "wal_handoff", "wal_pre_database")'
        anchor = f'if {lock_lookup}=="{mode}" && {role_lookup}=="creator"'
        guard("pre-L-"+mode, LOCK, anchor+" {enrollmentOwnerPipes.EnrollmentBarrierWrite('L')",
              PRE+"/"+mode+"/present=false", "want='L'", "creator")
    silence("pre-D", D+"adhoc_enroll.go", "sqliteuri.EnrollmentBarrierWrite('D')", PRE+"/before_directory/present=false", "D", "loser")
    for id, file, subtest in (
        ("P", A+"continuity_unix.go", "converges"),
        ("C", A+"continuity_unix.go", "base_continuity_entry"),
        ("E", A+"enroll.go", "converges"),
        ("R", A+"enroll.go", "base_pending_refusal"),
    ):
        silence("pub-"+id, file, f"sqliteuri.EnrollmentBarrierWrite('{id}')",
                PUB+"/"+subtest, id, "creator" if id == "P" else "loser")
    scope = 'enrollmentOwnerPipes.EnrollmentWALEnv(os.Getenv, "GO_WEFT_BOOT_MODE", "wal_publication")'
    guard("pub-L", LOCK, f'if {scope}=="continuity_publication"', PUB+"/converges",
          "publication contender did not wait for the owner", "loser")
    for id, file, call, test, witness, scope in (
        ("P-return", A+"enroll.go", "enrollmentRaceSignal('P',false)", "/base_pending_return", "want='P'", "local"),
        # The parent's own race reaches the native owner wait before any
        # subtest, so the parent's reader stage check is the control that
        # trips first; live_creator_before_lock never starts.
        ("P-wait", LOCK, "enrollmentOwnerPipes.EnrollmentBarrierWrite('U')", "", "reader stage 'P'", "local"),
        ("C", D+"adhoc_enroll.go", "enrollmentRaceSignal('C',false)", "/classified_control", "classified control stage", "local"),
    ):
        silence("recovery-"+id, file, call, WAL+test, id[0], "reader/creator", scope, witness)
    silence("recovery-D", A+"enroll.go", "enrollmentRaceSignal('D',true)",
            WAL, "D", "creator", witness="creator stage")

    arch = {"aarch64": "arm64", "arm64": "arm64", "x86_64": "amd64"}.get(platform.machine(), platform.machine())
    native = "lib/sqlite_"+platform.system().lower()+"_"+arch+".go"
    wal("recovery-native-R", native, 'if role!="reader"||enrollmentDriverRecovered{return}',
        'if role!="reader"||enrollmentDriverRecovered||true{return}', WAL+"/driver_barrier_control",
        "SQLite recovery barrier missing", "main recovery reader", "Darwin and Linux")
    wal("bootstrap-native-R", native, "enrollmentBootstrapDriver(tls,'R');return",
        "if false { enrollmentBootstrapDriver(tls,'R') };return", WAL+"/contended_healthy_recovery",
        "want='R'", "bootstrap recovery reader", "Darwin and Linux")
    wal("bootstrap-native-H", native, "enrollmentBootstrapDriver(tls,'H')",
        "if false { enrollmentBootstrapDriver(tls,'H') }", WAL+"/healthy_actual_use_recovery/direct-open",
        "healthy actual-use opener", "busy callback", "Darwin and Linux")
    wal("healthy-initialize", D+"store.go", 'panic("healthy fallback entered initialize")',
        'if false { panic("healthy fallback entered initialize") }', WAL+"/proof_initialize",
        "WAL initialize proof did not panic", "healthy initialize loser")
    wal("healthy-vdbe", native, "enrollmentHealthySQLGuard(tls,p)",
        "if false { enrollmentHealthySQLGuard(tls,p) }", WAL+"/proof_vdbe",
        "WAL vdbe proof did not panic", "healthy loser", "Darwin and Linux")
    for boundary, sub in (("provenance", "error_path_release"), ("eligibility", "after_eligibility_release")):
        before = f'return nil, out, errors.New("adhoc dispatch recovery fault after {boundary}")'
        # Without the eligibility sentinel the dispatch succeeds, so its exit
        # status is the first assertion that fault reaches.
        witness = ("fault dispatch should have failed" if boundary == "eligibility"
                   else "fault dispatch did not fail with the injected sentinel")
        wal("dispatch-"+boundary, D+"adhoc_owner.go", before, "if false { "+before+" }",
            DISPATCH+"/"+sub, witness, "dispatch", "outside sandbox")
    wal("dispatch-qualified", D+"adhoc_owner.go", "probeErr = &adhocBootstrapProbeError{cause: dispatchQualifiedProbe{}}",
        "if false { probeErr = &adhocBootstrapProbeError{cause: dispatchQualifiedProbe{}} }", DISPATCH+"/qualified_writer_start",
        "qualified dispatch entered the unqualified eligibility rendezvous", "dispatch", "outside sandbox")
    for name in ("authority_open", "writer_start", "post_provenance", "retained_released", "retained_released_qualified", "eligibility"):
        file = D+("adhoc_enroll.go" if name == "authority_open" else "adhoc_owner.go")
        test = DISPATCH+"/qualified_writer_start" if name in ("writer_start", "retained_released_qualified") else DISPATCH
        before = f'enrollmentCounterSample(s.path,"{name}")'
        witness = "qualified trace missing retained_released_qualified/writer_start" if "/" in test else f'missing ownership sample "{name}"'
        wal("counter-"+name, file, before, "if false { "+before+" }", test,
            witness, "dispatch", "outside sandbox")
    for id, file, before, after in (
        ("cause", "internal/cli/adhoc_enroll.go", "func enrollmentFailureTrace(err error){", "func enrollmentFailureTrace(err error){ if true {return}"),
        ("leaf", "sqlite/conn.go", 'str, rc, s), code: int(rc), enrollmentSite: enrollmentErrorSite()', 'str, rc, s), code: int(rc), enrollmentSite: ""'),
    ):
        wal("trace-"+id, file, before, after, WAL+"/filesystem_busy_kind", "filesystem barrier missed captured BUSY site", "filesystem creator")
    for mode in ("live_other", "concurrent", "authority_open", "authority_closed", "closed_pending"):
        if mode == "concurrent":
            before = "enrollmentFDBarrier.EnrollmentBarrierWrite('A')"
        elif mode == "live_other":
            before = "enrollmentNoSourceFD(o.path)"
        elif mode == "authority_open":
            before = "enrollmentCaptureTrace(fd,uint64(source.Ino),state,site)"
        elif mode == "authority_closed":
            # A reused authority fd must be reclassified from its new open.
            # Inheriting the closed entry's state is the fault this control
            # guards; the close-path transition is closed_pending's.
            before = "enrollmentSourceFDs[t]=enrollmentSourceFDEntry{state:state,site:site}"
        else:
            before = 'e.state="closed-pending"'
        file = A+"enrollment_owner.go" if mode in ("live_other", "concurrent") else "sqlite/conn.go"
        after = 'e.state="live-authority"' if mode == "closed_pending" else "if false { "+before+" }"
        if mode == "authority_closed":
            after = 'if e,ok:=enrollmentSourceFDs[t];ok&&e.state=="closed-pending"{state="live-authority"};'+before
        witness = {
            "live_other": "guard probe live_other did not panic",
            "concurrent": "concurrent rendezvous:",
            "authority_open": "authority_open captured no authority-owned fd",
            "authority_closed": "want live-other",
            "closed_pending": "closed_pending parked fd not recorded",
        }[mode]
        wal("fd-"+mode, file, before, after, DISPATCH+"/guard_fd_controls/"+mode,
            witness, mode, "outside sandbox")
