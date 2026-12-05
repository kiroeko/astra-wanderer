"""Run Go integration tests against an isolated PostgreSQL container."""

import argparse
from contextlib import contextmanager, nullcontext
from dataclasses import dataclass
from datetime import datetime
import json
import os
from pathlib import Path
import secrets
import shutil
import socket
import subprocess
import sys
import tempfile
import time
from urllib.error import HTTPError
from urllib.parse import urlsplit


SERVER = Path(__file__).resolve().parents[1]
SERVER_MODULE = "github.com/kiroeko/astra-wanderer/server"
DEFAULT_PACKAGES = [
    "./...",
    f"{SERVER_MODULE}/platform/...",
]
PLATFORM_ASSEMBLIES = {
    "rooms": "TestPostgresStandaloneRoomAuthority",
    "match": "TestPostgresStandaloneMatchTickets",
    "trade": "TestPostgresStandaloneInventoryAndTrading",
    "tournaments": "TestPostgresStandaloneTournamentsWithoutRoomHost",
    "commerce": "TestPostgresStandalonePurchasesAndRefunds",
}
REQUIRED_SERVER_TESTS = {
    (f"{SERVER_MODULE}/cmd/astra", f"TestPostgresCompleteAssemblyByNodeRole/{role}")
    for role in ("combined", "matchmaker", "room")
} | {
    (f"{SERVER_MODULE}/cmd/astra", "TestPostgresFullAssemblyFromEmptyDatabase"),
    (f"{SERVER_MODULE}/cmd/astra", "TestPostgresClusterPublishesOnlyPreparedHosts/room_after_slow_preparation"),
    (f"{SERVER_MODULE}/cmd/astra", "TestPostgresClusterPublishesOnlyPreparedHosts/combined_on_preparation_conflict"),
    (f"{SERVER_MODULE}/cmd/astra", "TestHostShutdownPhases"),
    (f"{SERVER_MODULE}/game", "TestPostgresGameplayReceiptsRollBackAndReplay/farm"),
    (f"{SERVER_MODULE}/game", "TestPostgresRetiredSettlementRetriesWhenDeletionStartsDuringRecipientQuery"),
    (f"{SERVER_MODULE}/game", "TestGameplayBuildDoesNotImportBackend"),
    (f"{SERVER_MODULE}/game", "TestPostgresRegistrationCreatesOneIndependentPlayerSave"),
    (f"{SERVER_MODULE}/game", "TestPostgresPersistentWorldScopesRoundTrip"),
    (f"{SERVER_MODULE}/game", "TestPostgresPlayerSafeReturnPersistsDefeatedFormation"),
    (f"{SERVER_MODULE}/game", "TestPostgresWorldBeaconsUseAuthoritativeVisitOrder"),
    (f"{SERVER_MODULE}/game", "TestPostgresDungeonClaimsAreAtomicAndIdempotent"),
    (f"{SERVER_MODULE}/game", "TestPostgresDungeonClaimClockHonorsActivityCutoff"),
    (f"{SERVER_MODULE}/game", "TestPostgresDungeonPartyReadsReadinessAfterLock"),
    (f"{SERVER_MODULE}/game", "TestPostgresWorldCollectionClaimsHaveOneOwnerAndGeneration"),
    (f"{SERVER_MODULE}/game", "TestPostgresOrdinaryGuardRefreshCommitsWithDrops"),
    (f"{SERVER_MODULE}/game", "TestPostgresQuestEntryUsesCommittedRoomPosition"),
    (f"{SERVER_MODULE}/game", "TestPostgresQuestMainExplicitRestart"),
    (f"{SERVER_MODULE}/game", "TestPostgresMainQuestSerializesWithGuestSeatOnLinkedMap/main_quest"),
    (f"{SERVER_MODULE}/game", "TestPostgresMainQuestSerializesWithGuestSeatOnLinkedMap/guest_reservation"),
    (f"{SERVER_MODULE}/game", "TestPostgresWorldVisitUnlockAndApprovalWindow"),
    (f"{SERVER_MODULE}/game", "TestPostgresReleasedVisitReturnsHomeWhenTargetCloses"),
    (f"{SERVER_MODULE}/game", "TestPostgresQuestRequirementsAndDirectReward"),
    (f"{SERVER_MODULE}/game", "TestPostgresQuestItemChecksConsumptionAndRetry"),
    (f"{SERVER_MODULE}/game", "TestPostgresQuestUniqueDeliverySurvivesMainRestart"),
    (f"{SERVER_MODULE}/game", "TestPostgresQuestAndDungeonCompeteForOneActivitySlot"),
    (f"{SERVER_MODULE}/game", "TestPostgresDungeonInviteDeadlineAndExclusiveRecipient"),
    (f"{SERVER_MODULE}/game", "TestPostgresShopUsesExactBalanceAndAtomicReceipt"),
    (f"{SERVER_MODULE}/game", "TestPostgresSpatialSafeReturnUsesAuthorityXYZ"),
    (f"{SERVER_MODULE}/game", "TestPostgresFormationCheckpointFencesAnOlderLineup"),
    (f"{SERVER_MODULE}/game", "TestPostgresQuestNodesAndDefeatsSurviveReentry"),
    (f"{SERVER_MODULE}/game", "TestPostgresQuestCreditsLateDefeatDuringOriginalParticipation"),
    (f"{SERVER_MODULE}/game", "TestPostgresQuestGuardStageFollowsPersistedNodeAndFiltersDefeats"),
    (f"{SERVER_MODULE}/game", "TestPostgresQuestRoomProjectionRecoversAfterInterruptedDelivery"),
    (f"{SERVER_MODULE}/game", "TestPostgresStableDefeatAndPassiveObjectives"),
    (f"{SERVER_MODULE}/game", "TestPostgresAchievementClaimsAreAtomicAndReplayable"),
    (f"{SERVER_MODULE}/game", "TestPostgresAchievementLevelGateUsesEventOccurrence"),
    (f"{SERVER_MODULE}/game", "TestPostgresGroundDropsReopenWithWorldAndMap"),
    (f"{SERVER_MODULE}/game", "TestPostgresSharedBackpackAndMail"),
    (f"{SERVER_MODULE}/game", "TestPostgresWorldLevelUnlockAndAdjustment"),
    (f"{SERVER_MODULE}/game", "TestPostgresExperienceMaterialUsesCampaignBackpack"),
    (f"{SERVER_MODULE}/game", "TestPostgresGrowthChangeFailureRollsBackUpgrade"),
    (f"{SERVER_MODULE}/game", "TestPostgresCharacterCopiesGrantMaterialsThenOverflow"),
    (f"{SERVER_MODULE}/game", "TestPostgresCharacterReachesEightyThroughSevenBreakthroughs"),
    (f"{SERVER_MODULE}/game", "TestPostgresCharacterEquipmentIsSharedByFormations"),
    (f"{SERVER_MODULE}/game", "TestPostgresFirstEquipmentPreservesCharacterHealth"),
    (f"{SERVER_MODULE}/game", "TestPostgresCharacterEquipmentConsumesUnlockedGearAndPreservesRankValue"),
    (f"{SERVER_MODULE}/game", "TestPostgresCharacterGrowthReplaysCommittedRoomProjection"),
    (f"{SERVER_MODULE}/game", "TestPostgresPublicPlayerProfileAndRenamePolicy"),
    (f"{SERVER_MODULE}/game", "TestPostgresStaminaRestorationOnlyConsumesOnce"),
    (f"{SERVER_MODULE}/game", "TestPostgresWorldBossLocksRosterAndRedeemsAtomically"),
    (f"{SERVER_MODULE}/game", "TestPostgresFoodEffectCommitsAndRecoversAcrossMaps"),
    (f"{SERVER_MODULE}/game", "TestPostgresCharacterAffinityUsesKillRosterAndSurvivesArchive"),
    (f"{SERVER_MODULE}/game", "TestPostgresHomeAffinityDeviceUsesAuthoritativeRangeAndCooldown"),
    (f"{SERVER_MODULE}/game", "TestPostgresCharacterSkillsSpendConfirmedMaterialsAndAffectOnlyTheirAction"),
    (f"{SERVER_MODULE}/game", "TestPostgresCriticalEncounterCompletionAndDirectRewards"),
    (f"{SERVER_MODULE}/game/leveling", "TestPlanUpgradeSettlesLevelsGoldAndChangeTogether"),
    (f"{SERVER_MODULE}/game/schedule", "TestWindowIncludesOpeningAndExcludesClosing"),
    (f"{SERVER_MODULE}/game/native", "TestBackendHTTPAndManagedUDP"),
    (f"{SERVER_MODULE}/game/native", "TestExpeditionFormationHandsOffControlWithoutHandingOffCombat/switch_allowed"),
    (f"{SERVER_MODULE}/game/native", "TestExpeditionFormationHandsOffControlWithoutHandingOffCombat/dungeon_locks_switch"),
    (f"{SERVER_MODULE}/game/native", "TestExpeditionFormationSelectsNextLivingBodyAfterDefeat/open"),
    (f"{SERVER_MODULE}/game/native", "TestExpeditionFormationSelectsNextLivingBodyAfterDefeat/manual_switch_locked"),
    (f"{SERVER_MODULE}/game/native", "TestExpeditionBeaconRestoresOnlyOccupyingFormation"),
    (f"{SERVER_MODULE}/game/native", "TestExpeditionArrowKeepsGrowthDamageAfterRestore"),
    (f"{SERVER_MODULE}/game/native", "TestExpeditionQuestStagesWakeOnlySelectedNearbyGuards"),
    (f"{SERVER_MODULE}/platform/core", "TestDomainWriteOwnership"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresPlatformIdentityAndExactlyOnceRedemption"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresUnfulfilledReversalFencesDelayedPaidProof"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresPurchaseLedgerErrorRollsBackDelivery"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresSteamOrderReconciliationAcrossHosts"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresRoomRewardCommitsScoresAssetsAndReceiptsTogether"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresAccountPurgeFencesMatchAllocationAndRequeuesPeers"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresScoreboardsMountWithoutAstraAssembly"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresStandaloneInventoryAndTrading/asset_commands"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresStandaloneInventoryAndTrading/retiring_account_blocks_exchange"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresWorldWriteRejectsRevokedSession"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresChatLiveRoomUsesCurrentTransportLink"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresSchemaComponentDependencies"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresWorldVisitApprovalIsConsumedByOneAdmission"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresPersonalPassageMovesRecoveryRecordWithSeat"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresDirectVisitExpiresAndRevokesWithFriendship"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresAdministratorOpensPlayableUsernameAccount"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresPasswordRecoveryConsumesCodeAndRevokesSessions"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresClientAnalyticsBatches"),
    (f"{SERVER_MODULE}/platform/backend", "TestPostgresClientAnalyticsBackpressure"),
} | {(f"{SERVER_MODULE}/platform/backend", test) for test in PLATFORM_ASSEMBLIES.values()}
if os.name == "nt":
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresProductionWorldLifecycles"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresProductionWorldLifecycles/world_visits"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresProductionWorldLifecycles/quest_guard_stages"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresProductionWorldLifecycles/owner_presence_expires"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresProductionWorldLifecycles/home_visits"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresProductionWorldLifecycles/home_furniture"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresProductionWorldLifecycles/device_takeover_preserves_dungeon"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresProductionWorldLifecycles/party_matchmaking_binds_each_device"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresGameDeviceTakeoverSurvivesHostLoss"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresWorldCombatLocksRankAndPartyPerEncounter"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresWorldBossRetainsParticipantsAndDefeat"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresSpatialFoodRevivalSurvivesPassageAndLogin"))
    for scenario in ("beacon_first", "food_first", "food_and_skill", "expires_while_joining"):
        REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", f"TestPostgresCharacterEffectsUseAuthorityAndSharedBuffRules/{scenario}"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresWorldPuzzleResetsForBothPlayers"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestExpeditionPuzzleDoorOpensMovementAndSurvivesReload"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresPlanarOutsideAggroAllowsGrowthWithoutAffinity"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPlanarMeleeOriginSurvivesSwitchAndCheckpoint"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresDungeonPartyReadyFromIndependentHome"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestSpatialQuestGuardCreditsBothPlayersAcrossCheckpoint"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresBeaconRecoversWholeFormation"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresVisitorRevivesAtPersonalBeaconAcrossMaps"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresVisitorRevivesAtPersonalBeaconAcrossMaps/AutomaticRevivalSurvivesDeviceTakeover"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresWorldVisitApprovalMovesAcrossHostsAndPreservesOrigin"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresTutorialReentryRevivesAtHiddenStart"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresSpatialAccidentAndTimedRevival"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresDungeonPartyAdmissionAndReturn"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresDungeonOwnerVoluntaryRoomLeaveReturnsParty"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresDungeonReturnResumesWhenWorldReopens"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresDungeonMatchCanWithdrawReady"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresDungeonRewardClockStartsWhenRewardOpens"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresSpatialDungeonEntryAndClear/linked_combat"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresSpatialDungeonEntryAndClear/mechanism_state"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresSpatialDungeonEntryAndClear/quest_clear_reward"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresPausedSideDialogueResumesAfterMainQuest"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresSpatialCampaignTravelFormationAndBeacon"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresSpatialCampaignTravelFormationAndBeacon/RejectedFormationCommitKeepsLiveRoster"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPlanarBossTargetingKeepsEncounterWithoutAwardingKillCredit"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestExpeditionDetachedArrowHitsAfterRestoreAndSeatReuse"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestSpatialCampaignUsesFighterStatsAndIndependentActionCooldowns"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestSpatialWeaponSweepUsesTimedContactAndSurvivesReplay"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestSpatialHoldTiersUseReleasePoseAndSharedCooldown"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestSpatialChargeInterruptionAndResistance/later-lethal"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestSpatialChargeInterruptionAndResistance/first-release"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestSpatialProjectileSweepsHeightBlockerAndKeepsOriginalCaster/thin-wall"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestSpatialFormationEditAndNextLivingSlot"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestSpatialCheckpointRestoresSharedMechanismProjection"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestSpatialDungeonOutgoingFighterStillTakesItsHit"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresLinkedDungeonWaitsForEligibleLateTeammate"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresDungeonStoryUnlockTrialAndQuota"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresDungeonActivityCutoffKeepsIssuedEntry"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestDungeonGuardProgressSurvivesReplayCheckpoint"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestDungeonCancelsWhenASeatIsStillLoading"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestActivityRestrictionStaysWithSeatAcrossFighterSwitch"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestActivityRestrictionReachesFighterAdmittedInSameTick"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestDungeonWipeStaysFailed"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresDungeonWaitsForAllocatedTeammate"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresDungeonRewardsUseCompletionRoster/trial-free"))
    REQUIRED_SERVER_TESTS.add((f"{SERVER_MODULE}/game/native", "TestPostgresDungeonRewardsUseCompletionRoster/trial-station"))
EXAMPLE_ASSEMBLIES = {
    "storage": "TestPostgresAccountsAndStorageFromEmptyDatabase",
    "configs": "TestPostgresConfigurationFromEmptyDatabase",
    "inbox": "TestPostgresInboxFromEmptyDatabase",
    "chat": "TestPostgresChatAndRelationshipsFromEmptyDatabase",
    "guilds": "TestPostgresGuildsFromEmptyDatabase",
}
REQUIRED_EXAMPLE_TESTS = {
    (f"{SERVER_MODULE}/examples/cmd/timetrial", "TestPostgresTimeTrialStartsFromEmptyDatabase"),
} | {(f"{SERVER_MODULE}/examples/assembly", test) for test in EXAMPLE_ASSEMBLIES.values()}
REQUIRED_DUEL_TESTS = {
    (f"{SERVER_MODULE}/examples/duel", f"TestPostgresHostedDuelFromEmptyDatabase{case}")
    for case in ("", "/failed_publication_leaves_no_host", "/draining_excludes_placements_while_renewing")
}


@dataclass(frozen=True)
class PostgreSQLFixture:
    docker: list[str]
    container: str
    name: str
    user: str
    dsn: str

    def command(self, program, *args):
        return [*self.docker, "exec", "-i", self.container, program, "--username", self.user, *args]

    def exec(self, *args, **kwargs):
        kwargs.setdefault("check", True)
        kwargs.setdefault("timeout", 15)
        if kwargs.get("text"):
            kwargs.setdefault("encoding", "utf-8")
        command = self.command("psql", "--no-psqlrc", "--set", "ON_ERROR_STOP=1", "--dbname", self.name, *args)
        return subprocess.run(command, **kwargs)

    def now(self):
        result = self.exec("--tuples-only", "--no-align", "--command", "SELECT statement_timestamp()",
                           capture_output=True, text=True)
        return datetime.fromisoformat(result.stdout.strip())

    def create_empty_database(self, name: str) -> str:
        subprocess.run(self.command("createdb", "--template", "template0", name), check=True, timeout=15)
        return urlsplit(self.dsn)._replace(path=f"/{name}").geturl()


def docker_command(distro: str | None) -> list[str]:
    if distro:
        return ["wsl.exe", "--distribution", distro, "--exec", "docker"]
    candidates = []
    if shutil.which("docker"):
        candidates.append(["docker"])
    if os.name == "nt" and shutil.which("wsl.exe"):
        candidates.append(["wsl.exe", "--exec", "docker"])
    for command in candidates:
        try:
            status = subprocess.run([*command, "info", "--format", "{{.ServerVersion}}"],
                                    capture_output=True, timeout=8)
            if status.returncode == 0:
                return command
        except (OSError, subprocess.TimeoutExpired):
            continue
    raise RuntimeError("No running Docker engine found. Start Docker or specify a running WSL distro with --wsl-distro.")


@contextmanager
def temporary_postgresql(docker: list[str], image: str):
    name = f"astra-pg-test-{secrets.token_hex(6)}"
    user, database, password = "astra_test", "astra_test", secrets.token_hex(24)
    monitor = None
    try:
        subprocess.run([
            *docker, "run", "--detach", "--rm", "--name", name,
            "--publish", "127.0.0.1::5432",
            "--tmpfs", "/var/lib/postgresql/data",
            "--env", f"POSTGRES_USER={user}",
            "--env", f"POSTGRES_PASSWORD={password}",
            "--env", f"POSTGRES_DB={database}",
            "--env", "POSTGRES_INITDB_ARGS=--encoding=UTF8 --locale=C",
            image,
        ], stdout=subprocess.DEVNULL, check=True, timeout=120)
        # Keep the Docker CLI attached in WSL while Windows runs the tests.
        # Otherwise WSL can idle out and tear down the published port.
        monitor = subprocess.Popen([*docker, "wait", name], stdout=subprocess.DEVNULL)
        published = subprocess.check_output([*docker, "port", name, "5432/tcp"], text=True, timeout=10).strip()
        host, port_text = published.rsplit(":", 1)
        if host != "127.0.0.1":
            raise RuntimeError("Expected PostgreSQL to be published on the loopback address.")
        port = int(port_text)
        deadline = time.monotonic() + 35
        while time.monotonic() < deadline:
            if monitor.poll() is not None:
                raise RuntimeError("Temporary PostgreSQL stopped during startup.")
            ready = subprocess.run([*docker, "exec", name, "pg_isready", "-h", "127.0.0.1", "-U", user, "-d", database],
                                   capture_output=True, timeout=5)
            if ready.returncode == 0:
                try:
                    with socket.create_connection((host, port), timeout=1):
                        break
                except OSError:
                    pass
            time.sleep(0.25)
        else:
            raise RuntimeError("Temporary PostgreSQL did not become reachable on the loopback address.")
        dsn = f"postgres://{user}:{password}@{host}:{port}/{database}?sslmode=disable"
        yield PostgreSQLFixture(docker, name, database, user, dsn)
    finally:
        if monitor is not None and monitor.poll() is not None:
            print("Temporary PostgreSQL stopped before cleanup.", file=sys.stderr)
        subprocess.run([*docker, "stop", "--time", "4", name], capture_output=True, timeout=15)
        if monitor is not None:
            monitor.wait(timeout=10)


@contextmanager
def temporary_workspace():
    directory = tempfile.TemporaryDirectory(prefix="astra-pg-test-")
    try:
        yield Path(directory.name)
    finally:
        # Windows can retain a handle to a fixture executable after exit.
        deadline = time.monotonic() + 15
        while True:
            try:
                directory.cleanup()
                break
            except OSError as error:
                if getattr(error, "winerror", None) != 32 or time.monotonic() >= deadline:
                    raise
                time.sleep(0.5)


def run_go_acceptance(directory: Path, env: dict[str, str], packages: list[str],
                      required: set[tuple[str, str]]) -> int:
    pending = required.copy()
    test_output: dict[str, list[str]] = {}
    with subprocess.Popen(["go", "test", "-json", "-p=1", "-count=1", *packages],
                          cwd=directory, env=env, stdout=subprocess.PIPE,
                          text=True, encoding="utf-8", errors="replace") as process:
        for line in process.stdout:
            try:
                event = json.loads(line)
            except json.JSONDecodeError:
                print(line, end="")
                continue
            package, test = event.get("Package"), event.get("Test")
            action = event.get("Action")
            if action == "pass" and (package, test) in pending:
                pending.remove((package, test))
                print(f"PASS {package} {test}", flush=True)
            if action == "fail" and not test:
                print("".join(test_output.pop(package, [])), end="")
            elif action == "pass" and not test:
                test_output.pop(package, None)
            if output := event.get("Output"):
                if test:
                    test_output.setdefault(package, []).append(output)
                elif output != "PASS\n":
                    print(output, end="", flush=True)
        result = process.wait()
    if result:
        return result
    if pending:
        print("Required PostgreSQL tests did not report PASS:", file=sys.stderr)
        for package, test in sorted(pending):
            print(f"  {package} {test}", file=sys.stderr)
        return 1
    return 0


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", default="postgres:17-bookworm")
    parser.add_argument("--wsl-distro", help="run Docker from this WSL distribution")
    parser.add_argument("--redis", action="store_true", help="start a disposable Redis 8 and enable Redis integration tests")
    parser.add_argument("--native", type=Path, help="use an existing Astra native library")
    parser.add_argument("--client", action="store_true", help="build and run native C# client fixtures")
    parser.add_argument("--cluster", action="store_true", help="test the actual Windows host and C# SDK across processes")
    parser.add_argument("--godot", type=Path, help="run Godot scenes against the two-host fixture")
    release = parser.add_mutually_exclusive_group()
    release.add_argument("--release-client", type=Path, help="verify a standalone Windows release against matched and mixed deployments")
    release.add_argument("--release-pair", nargs=3, action="append", type=Path, metavar=("CLIENT_ZIP", "SERVER_EXE", "NATIVE_DLL"),
                         help="repeat twice to verify two independently built Windows releases and all cross-swaps")
    parser.add_argument("--backup", action="store_true", help="verify backup and restore into a separate database")
    parser.add_argument("--certified", action="store_true", help="also verify the signed GNS handshake across two hosts")
    parser.add_argument("--tls-openssl", type=Path, help="OpenSSL executable for the optional HTTPS fixture")
    parser.add_argument("--expedition-soak", type=int, metavar="SECONDS", help="verify the eight-player expedition under sustained play")
    parser.add_argument("--drop-journal", action="store_true", help="force a database wait, kill the host and recover personal drops")
    parser.add_argument("--host-failover", action="store_true", help="kill a clustered host and confirm its players rejoin on a survivor")
    parser.add_argument("--match-roles", action="store_true", help="exercise room-worker capacity recovery and replacement HTTP-only matchmakers")
    parser.add_argument("--traefik", type=Path, help="portable Windows Traefik executable for public HTTP/SSE and GNS failover")
    parser.add_argument("go_args", nargs=argparse.REMAINDER, help="Astra and platform Go packages and flags after --")
    args = parser.parse_args()
    if args.release_pair and (os.name != "nt" or len(args.release_pair) != 2):
        parser.error("--release-pair requires two sets of Windows artifacts")
    if args.expedition_soak is not None and args.expedition_soak < 30:
        parser.error("--expedition-soak requires at least 30 seconds")
    packages = args.go_args[1:] if args.go_args[:1] == ["--"] else args.go_args
    try:
        if args.native:
            native = args.native.resolve(strict=True)
        elif os.name == "nt":
            native = SERVER / "out/bridge/Release/astra_native.dll"
        else:
            architecture = subprocess.check_output(["go", "env", "GOHOSTARCH"], cwd=SERVER, text=True).strip()
            native = SERVER / f"out/bridge/linux-{architecture}/libastra_native.so"
        if (not packages or args.native) and not native.is_file():
            raise RuntimeError("Full PostgreSQL acceptance requires the native bridge. Build it with server/scripts/setup.py or pass --native.")
        with temporary_workspace() as work:
            docker = docker_command(args.wsl_distro)
            redis_context = nullcontext()
            if args.redis:
                from redis_live_recovery import temporary_redis
                redis_context = temporary_redis(docker)
            with temporary_postgresql(docker, args.image) as database, redis_context as redis:
                return run_tests(database, work, args, native, packages, redis=redis)
    except subprocess.CalledProcessError as error:
        print(f"PostgreSQL test fixture command exited with status {error.returncode}.", file=sys.stderr)
    except subprocess.TimeoutExpired:
        print("Timed out while starting or stopping the PostgreSQL test fixture.", file=sys.stderr)
    except HTTPError as error:
        print(f"PostgreSQL test fixture received HTTP {error.code} on {urlsplit(error.url).path}.", file=sys.stderr)
    except (OSError, RuntimeError) as error:
        print(f"Database test setup failed: {error}", file=sys.stderr)
    return 1


def run_tests(database: PostgreSQLFixture, directory: Path, args, native: Path, packages: list[str], *, redis=None) -> int:
    config = directory / "isolated.json"
    settings = {"format_version": 1, "database": {"dsn": database.dsn},
                "accounts": {"public_registration": True, "self_service_deletion": True},
                "host": {"record_directory": str(directory / "journals"), "cluster_key": secrets.token_hex(32)},
                "smtp": {"enabled": False}, "steam": {"enabled": False},
                # The optional framework scenarios exercise explicit room reservations.
                "gameplay": {"special_room_modes": ["arena", "expedition", "farm", "skyway"]},
                "modes": {"farm": {"ticks_per_second": 30}}}
    env = dict(os.environ, ASTRA_TEST_POSTGRES_DSN=database.dsn)
    env.pop("ASTRA_EXAMPLE_TEST_POSTGRES_DSN", None)
    env.pop("ASTRA_TEST_REDIS_URL", None)
    env["ASTRA_FULL_SCHEMA_TEST_POSTGRES_DSN"] = database.create_empty_database("astra_full_schema_test")
    for name in PLATFORM_ASSEMBLIES:
        env[f"ASTRA_{name.upper()}_TEST_POSTGRES_DSN"] = database.create_empty_database(f"astra_{name}_test")
    if redis is not None:
        settings["redis"] = {"url": redis.url}
        env["ASTRA_TEST_REDIS_URL"] = redis.url
    config.write_text(json.dumps(settings), encoding="utf-8")
    if native.is_file():
        env["ASTRA_NATIVE_DLL"] = str(native)
    godot = args.godot.resolve(strict=True) if args.godot else None
    openssl = args.tls_openssl.resolve(strict=True) if args.tls_openssl else None
    traefik = args.traefik.resolve(strict=True) if args.traefik else None
    if traefik is not None and not traefik.is_file():
        raise RuntimeError("--traefik must point to a Windows executable file.")
    certified = args.certified or openssl is not None
    cluster = args.cluster or godot is not None or certified
    if args.client or cluster or args.expedition_soak or args.drop_journal or args.host_failover or args.match_roles or traefik:
        if not native.is_file():
            raise RuntimeError("Build the native library with server/scripts/setup.py, or specify it with --native.")
        client = SERVER.parent / "client/network/Astra.Network.Tests"
        output = directory / "managed-client"
        subprocess.run(["dotnet", "build", client, "-c", "Release", "--nologo", "-o", output,
                        f"-p:AstraNativeDll={native}"], check=True, timeout=90)
        env["ASTRA_CLIENT_TEST_DLL"] = str(output / "Astra.Network.Tests.dll")

    # Packages share the same real database and local hosts. Isolate their
    # scheduling while allowing controlled intra-test concurrency.
    print("Running Astra and platform against the PostgreSQL fixture.", flush=True)
    if packages:
        result = subprocess.run(["go", "test", "-p=1", "-count=1", *packages], cwd=SERVER, env=env).returncode
    else:
        required = set(REQUIRED_SERVER_TESTS)
        if os.name == "nt" and "ASTRA_CLIENT_TEST_DLL" in env:
            required.add((f"{SERVER_MODULE}/game/native", "TestManagedDegradedLinkUDP"))
            required.add((f"{SERVER_MODULE}/game/native", "TestManagedGNSLaneRecoveryWithSDK"))
            required.add((f"{SERVER_MODULE}/game/native", "TestPostgresManagedArenaRecoversAcrossSignedProductionHosts"))
            required.add((f"{SERVER_MODULE}/game/native", "TestPostgresExpeditionStreamsDenseMapAcrossHosts"))
            required.add((f"{SERVER_MODULE}/game/native", "TestPostgresPersonalWorldSharedDoorAndResourceRefresh"))
            required.add((f"{SERVER_MODULE}/game/native", "TestPostgresExpeditionPursuitAcrossOneRoomSeam"))
            required.add((f"{SERVER_MODULE}/game/native", "TestPostgresPersonalWorldRalliesEightPlayersAcrossSignedProductionHosts"))
            required.add((f"{SERVER_MODULE}/game/native", "TestPostgresPersonalExpeditionResumesEightOriginalSeatsAcrossSignedHosts"))
        if os.name == "nt" and env.get("ASTRA_TEST_GODOT_EXE"):
            required.add((f"{SERVER_MODULE}/game/native", "TestPostgresGodotReturnsVisitorWhenWorldOwnerLogsOut"))
            required.add((f"{SERVER_MODULE}/game/native", "TestPostgresGodotExpeditionPursuitAcrossOneRoomSeam"))
            required.add((f"{SERVER_MODULE}/game/native", "TestPostgresGodotFirstPlayerArrival"))
            required.add((f"{SERVER_MODULE}/game/native", "TestPostgresGodotConfirmsDungeonExchange"))
            required.add((f"{SERVER_MODULE}/game/native", "TestPostgresGodotReturnsAfterDungeonFailure"))
            required.add((f"{SERVER_MODULE}/game/native", "TestPostgresSkywayGodotSceneStreaming"))
            required.add((f"{SERVER_MODULE}/game/native", "TestPostgresProductionWorldLifecycles/godot_home_furniture"))
            required.add((f"{SERVER_MODULE}/game/native", "TestPostgresGodotGameDeviceHandoff"))
        result = run_go_acceptance(SERVER, env, DEFAULT_PACKAGES, required)
    if result != 0:
        return result

    example_dsn = database.create_empty_database("astra_examples_test")
    example_env = dict(os.environ, GOWORK="off", ASTRA_EXAMPLE_TEST_POSTGRES_DSN=example_dsn)
    example_env.pop("ASTRA_TEST_POSTGRES_DSN", None)
    example_env.pop("ASTRA_DUEL_TEST_POSTGRES_DSN", None)
    for name in EXAMPLE_ASSEMBLIES:
        example_env[f"ASTRA_{name.upper()}_TEST_POSTGRES_DSN"] = database.create_empty_database(f"astra_{name}_test")
    example_required = set(REQUIRED_EXAMPLE_TESTS)
    if native.is_file():
        example_env["ASTRA_NATIVE_DLL"] = str(native)
        example_env["ASTRA_DUEL_TEST_POSTGRES_DSN"] = database.create_empty_database("astra_duel_test")
        example_required.update(REQUIRED_DUEL_TESTS)
    print("Running standalone assemblies against separate empty PostgreSQL databases.", flush=True)
    result = run_go_acceptance(SERVER / "examples", example_env, ["./..."], example_required)
    if result != 0:
        return result

    if cluster or args.expedition_soak or args.drop_journal or args.host_failover:
        import postgres_scenarios as scenarios
        if cluster:
            scenarios.check_cluster(directory, native, env, godot, certified, openssl, database, redis=redis)
        elif args.host_failover:
            scenarios.check_lease_failover(directory, native, env, database)
        if args.expedition_soak:
            scenarios.check_expedition_soak(directory, native, env, args.expedition_soak)
    if args.drop_journal:
        from postgres_fault_tests import check_drop_journal
        check_drop_journal(database, directory, native, env, start_host=scenarios.game_host)
    if args.match_roles:
        from postgres_match_roles import check_match_roles
        check_match_roles(directory, native, env, database)
    if traefik is not None:
        from postgres_proxy_routes import check_proxy_routes
        check_proxy_routes(directory, native, env, database, traefik)
    if args.backup:
        from postgres_fault_tests import check_backup_restore
        check_backup_restore(database, directory)
    if args.release_client:
        from postgres_release import check_release
        check_release(directory, native, env, database, args.release_client.resolve(strict=True))
    if args.release_pair:
        from postgres_release import check_release_matrix
        check_release_matrix(directory, env, database, args.release_pair)
    return 0


if __name__ == "__main__":
    sys.stdout.reconfigure(errors="backslashreplace")
    raise SystemExit(main())
