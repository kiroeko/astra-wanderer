using System.Diagnostics;
using Astra.Network;
using ResultCode = Astra.Network.Wire.ResultCode;

internal static class CheckpointReconnectChecks
{
    internal static void Run(string source, string replacement)
    {
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        Task<string?>? publication = null;
        var polls = 0;
        using var client = new GameClient(new ClientOptions
        {
            AllowDirectIp = true,
            Reconnect = new ReconnectPolicy { MaxAttempts = 1, MaxDuration = TimeSpan.FromSeconds(7) },
        }, resolveReconnect: _ =>
        {
            ++polls;
            if (publication?.IsCompletedSuccessfully != true || publication.Result != "PUBLISHED")
                return Task.FromResult<RoomReconnectTarget?>(null);
            Console.WriteLine("DIALING");
            return Task.FromResult<RoomReconnectTarget?>(new(replacement, true, null, "destination"));
        });
        var baselines = new List<(ulong Tick, ulong Input)>();
        client.AuthorityUpdated += view =>
        {
            if (view.Stream == AuthorityStream.Snapshot && view.Baseline)
                baselines.Add((view.Tick, view.ConsumedInputSequence));
        };
        client.Connect(source, "sdk-recovery", "fighter"u8, authorityGeneration: "source");
        Wait(() => client.State == ClientState.Active, "source admission");
        var epoch = client.Epoch;
        var actor = client.ActorId;
        var firstTick = client.LatestTick;
        Console.WriteLine("CAPTURE");
        Require(Console.ReadLine() == "CAPTURED", "The source checkpoint was not captured.");
        for (var index = 0; index < 2; ++index)
        {
            for (var sample = 0; sample < 4; ++sample)
                Require(client.TryQueueStepInput(client.LatestTick, [(byte)sample], out _), "Could not queue a fixed-step input.");
            var through = (ulong)(index + 1) * 4;
            Wait(() => client.LastInputAcknowledged == through, "source input receipts");
        }
        Wait(() => client.LatestTick >= firstTick + 50, "advancing far past the checkpoint");
        Require(client.TryQueueAction(2, [], out var buff) && buff == 1, "Could not queue the original buff.");
        Wait(() => Received(buff), "source action receipt");
        var priorTick = client.LatestTick;
        client.Reconnect();
        publication = Task.Run(Console.ReadLine);
        Console.WriteLine("TRANSFER");
        Wait(() => polls >= 3, "waiting for the authority locator");
        Require(client.ReconnectAttempts == 0, "A pending authority consumed the UDP attempt budget.");
        Console.WriteLine("WAITING");
        Wait(() => client.State == ClientState.Active && client.LastInputAcknowledged == 8 && HasBuff(), "replaying the retained inputs and action");
        Require(baselines.Count == 2 && baselines[1].Tick < priorTick && baselines[1].Input == 0 && client.Epoch == epoch &&
            client.ActorId == actor && client.ReconnectAttempts == 1,
            $"Replaying started from {string.Join(", ", baselines)} after tick {priorTick}, with actor {client.ActorId}/{actor}, " +
            $"epoch {client.Epoch}/{epoch} and {client.ReconnectAttempts} attempts.");
        Require(client.TryQueueStepInput(client.LatestTick, [9], out var continued) && continued == 9, "Inputs did not continue their original sequence.");
        Require(client.TryQueueAction(1, [], out var attack) && attack == 2, "Actions did not continue their original sequence.");
        Wait(() => Received(attack), "new action after recovery");
        Wait(() => client.LastInputAcknowledged == 9, "new input after recovery");
        Console.WriteLine("RECOVERED");

        bool HasBuff()
        {
            foreach (var entity in client.LatestActors)
                if (entity.Id == actor)
                    foreach (var status in entity.Statuses.Span)
                        if (status.Id == 1 && status.ExpiresAtTick > client.LatestTick)
                            return true;
            return false;
        }

        bool Received(ulong sequence)
        {
            foreach (var receipt in client.Results)
                if (receipt.Sequence == sequence && receipt.Code is ResultCode.Applied or ResultCode.Rejected)
                    return true;
            return false;
        }

        void Wait(Func<bool> done, string description)
        {
            var timer = Stopwatch.StartNew();
            while (!done())
            {
                client.Update();
                Require(baselines.Count < 2 || !Received(1), "The historical action emitted a second receipt.");
                if (client.State == ClientState.Failed || timer.Elapsed > TimeSpan.FromSeconds(6))
                    throw new InvalidOperationException($"Waiting for {description}: {client.State} {client.Error}.");
                Thread.Sleep(3);
            }
        }

        static void Require(bool valid, string message)
        {
            if (!valid)
                throw new InvalidOperationException(message);
        }
    }
}
