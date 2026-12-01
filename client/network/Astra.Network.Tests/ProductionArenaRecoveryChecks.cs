using System.Diagnostics;
using System.Net;
using System.Text.Json;
using Astra.Network;
using Astra.Network.Wire;

internal static class ProductionArenaRecoveryChecks
{
    private const uint Npc = 1u << 31;
    private const uint Melee = 1;
    private const uint AttackBuff = 2;
    private const uint AttackBuffStatus = 1;

    private sealed record Participant(string Origin, string Room, string Character, string Username, string Password, bool Lead);

    internal static void Run()
    {
        var player = JsonSerializer.Deserialize<Participant>(Console.ReadLine()!,
            new JsonSerializerOptions(JsonSerializerDefaults.Web))!;
        using var api = new BackendClient(player.Origin);
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(60));
        var stop = timeout.Token;
        api.LoginAsync(player.Username, player.Password, stop).GetAwaiter().GetResult();
        var grant = api.ReserveAsync(player.Room, player.Character, stop).GetAwaiter().GetResult();
        var source = grant.Room.Node;
        Require(!source.DirectIp && !string.IsNullOrEmpty(source.UdpIdentity) && source.Api != player.Origin &&
            !string.IsNullOrEmpty(grant.AuthorityGeneration), "Expected a signed arena grant from the other process.");

        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        var prepared = source;
        Task<string?>? allowDial = null;
        var notifiedDialReady = 0;
        api.PrepareUdpAsync(source, stop).GetAwaiter().GetResult();
        using var client = new GameClient(new ClientOptions
        {
            ExpectedUdpHost = source.UdpIdentity,
            Reconnect = new ReconnectPolicy
            {
                MaxDuration = TimeSpan.FromSeconds(35), MaxAttempts = 8,
                MaxDelay = TimeSpan.FromMilliseconds(250), AttemptTimeout = TimeSpan.FromSeconds(5),
            },
        }, resolveReconnect: async cancellation =>
        {
            try
            {
                var location = await api.LocateRoomSeatAsync(player.Room, player.Character, cancellation);
                if (location is null)
                    return null;
                var node = location.Node;
                Require(!node.DirectIp && !string.IsNullOrEmpty(node.UdpIdentity),
                    "The arena locator returned an unsigned endpoint.");
                if (prepared != node)
                {
                    Require(node.Id != source.Id && node.UdpIdentity != source.UdpIdentity && node.Udp != source.Udp &&
                        node.Api == player.Origin && location.AuthorityGeneration != grant.AuthorityGeneration,
                        "The survivor did not advertise its own signed endpoint and authority generation.");
                    await api.PrepareUdpAsync(node, cancellation);
                    cancellation.ThrowIfCancellationRequested();
                    prepared = node;
                }
                if (node != source && allowDial is { } permission)
                {
                    if (Interlocked.Exchange(ref notifiedDialReady, 1) == 0)
                        Console.WriteLine("DIAL_READY");
                    Require(await permission.WaitAsync(cancellation) == "DIAL", "Expected permission to dial the recovered room.");
                }
                return new(node.Udp, node.DirectIp, node.UdpIdentity, location.AuthorityGeneration);
            }
            catch (BackendException error) when (error.Status is HttpStatusCode.TooManyRequests or HttpStatusCode.BadGateway or
                HttpStatusCode.ServiceUnavailable or HttpStatusCode.GatewayTimeout) { return null; }
            catch (HttpRequestException) { return null; }
        });

        var baselines = new List<(ulong Tick, ActorState Fighter, ActorState Opponent, int Actors)>();
        var receipts = new Dictionary<ulong, ActionReceipt>();
        client.AuthorityUpdated += update =>
        {
            if (update.Stream == AuthorityStream.Snapshot && update.Baseline)
                baselines.Add((update.Tick, GetActor(client.ActorId), GetActor(Npc), client.LatestActors.Length));
        };
        client.Connect(source.Udp, player.Room, grant.GetTicketBytes(), authorityGeneration: grant.AuthorityGeneration!);
        Wait(() => client.State == ClientState.Active && GetActor(Npc).Health > 0, "signed source admission");
        var actor = client.ActorId;
        var epoch = client.Epoch;
        var resumeToken = client.CopyResumeToken();
        Console.WriteLine($"JOINED {actor} {epoch}");

        ulong lostSequence = 0;
        ulong checkpoint = 0;
        ulong lastSourceTick = 0;
        ulong buffExpiry = 0;
        int woundedHealth;
        if (player.Lead)
        {
            woundedHealth = checked((int)ReadTick("BUFF"));
            Wait(() => GetActor(Npc).Health == woundedHealth, "the other seat's wound on the NPC");
            var buff = Action(melee: false, expected: 1);
            Wait(() => GetActor(actor).TryGetStatus(AttackBuffStatus, out var timed) && timed.IsActiveAt(client.LatestTick),
                "the confirmed attack boost");
            GetActor(actor).TryGetStatus(AttackBuffStatus, out var status);
            buffExpiry = status.ExpiresAtTick;
            Require(buffExpiry == buff.Tick + 3 * client.TickRate, "The source used an unexpected boost duration.");
            Console.WriteLine($"BUFF {buff.Tick} {buffExpiry}");
            checkpoint = ReadTick("ADVANCE");
            Wait(() => client.LatestTick >= checkpoint + 12, "advancing past the durable checkpoint");
            lastSourceTick = client.LatestTick;
            Console.WriteLine($"CRASH {lastSourceTick}");
            // Don't pump the old endpoint between this signal and queueing the pending action.
            Require(Console.ReadLine() == "CRASHED", "The live production process was not stopped.");
            Require(client.TryQueueAction(AttackBuff, [1, 0, 0, 0], out lostSequence) && lostSequence == 2,
                "Could not queue the original pending action for round 1.");
            allowDial = Task.Run(Console.ReadLine, stop);
        }
        else
        {
            Require(ReadCommand() == "HIT", "Expected to wound the source NPC.");
            var before = GetActor(Npc).Health;
            Action(melee: true, expected: 1);
            Wait(() => GetActor(Npc).Health < before, "authoritative NPC damage");
            woundedHealth = GetActor(Npc).Health;
            Require(woundedHealth > 0, "The second seat ended the fight before the checkpoint.");
            Console.WriteLine($"HIT {woundedHealth}");
            allowDial = Task.Run(Console.ReadLine, stop);
        }

        Wait(() => client.State == ClientState.Active && prepared != source && baselines.Count == 2 &&
            (lostSequence == 0 || receipts.ContainsKey(lostSequence)), "automatic REST discovery and signed seat recovery", 38);
        var restored = baselines[1];
        Require(client.ActorId == actor && client.Epoch == epoch && restored.Fighter.Id == actor && restored.Actors == 3 &&
            restored.Opponent.Id == Npc && restored.Opponent.Health == woundedHealth &&
            client.CopyResumeToken().SequenceEqual(resumeToken) && client.ReconnectAttempts > 0,
            "The survivor changed the original arena seat, epoch, token or wounded NPC.");
        if (player.Lead)
        {
            Require(restored.Tick >= checkpoint && restored.Tick < lastSourceTick &&
                restored.Fighter.TryGetStatus(AttackBuffStatus, out var status) &&
                status.ExpiresAtTick == buffExpiry && status.IsActiveAt(restored.Tick),
                $"Expected the original active buff at the recovered tick {restored.Tick}, from {checkpoint} through {lastSourceTick}.");
            var receipt = receipts[lostSequence];
            Require(receipt.Tick >= restored.Tick && receipt.Code == ResultCode.Rejected,
                $"The original pending action lost its receipt or round payload. Result {receipt}.");
        }
        Console.WriteLine($"RESUMED {restored.Tick} {actor} {epoch} {woundedHealth} {buffExpiry} {client.ReconnectAttempts}");

        if (player.Lead)
        {
            Require(ReadCommand() == "FINISH", "Both players must resume before finishing the arena.");
            Action(melee: true, expected: 3);
            Wait(() => GetActor(Npc).Health == 0, "the resumed attack defeating the NPC");
            Console.WriteLine("WON");
        }
        Require(ReadCommand() == "STOP", "Expected the committed reward check to complete.");

        ActorState GetActor(uint id)
        {
            foreach (var entity in client.LatestActors)
                if (entity.Id == id)
                    return entity;
            return default;
        }

        ActionReceipt Action(bool melee, ulong expected)
        {
            Require(client.TryQueueAction(melee ? Melee : AttackBuff, [], out var sequence) &&
                sequence == expected, $"Expected the next original sequence {expected}. Got {sequence}.");
            Wait(() => receipts.ContainsKey(sequence), $"action {sequence} receipt");
            var receipt = receipts[sequence];
            Require(receipt.Code == ResultCode.Applied, $"The arena did not apply action {sequence}. Result {receipt}.");
            return receipt;
        }

        string? ReadCommand()
        {
            var command = Task.Run(Console.ReadLine, stop);
            Wait(() => command.IsCompleted, "the process-test command");
            return command.GetAwaiter().GetResult();
        }

        ulong ReadTick(string verb)
        {
            var words = ReadCommand()?.Split(' ');
            Require(words?.Length == 2 && words[0] == verb, $"Expected the process-test command {verb}.");
            return ulong.Parse(words![1]);
        }

        void Wait(Func<bool> done, string description, int seconds = 8)
        {
            var timer = Stopwatch.StartNew();
            while (!done())
            {
                client.Update();
                foreach (var receipt in client.Results)
                    Require(receipts.TryAdd(receipt.Sequence, receipt), $"Action {receipt.Sequence} emitted a second final receipt.");
                if (client.State == ClientState.Failed || timer.Elapsed > TimeSpan.FromSeconds(seconds))
                    throw new InvalidOperationException($"Waiting for {description}. {client.State}, {client.Error}, UDP {client.TransportReason}.");
                Thread.Sleep(4);
            }
        }
    }

    private static void Require(bool valid, string message)
    {
        if (!valid)
            throw new InvalidOperationException(message);
    }
}
