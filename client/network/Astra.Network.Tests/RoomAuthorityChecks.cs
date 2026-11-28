using System.Buffers.Binary;
using System.Diagnostics;
using Astra.Network;
using Astra.Network.Wire;

internal static class RoomAuthorityChecks
{
    private const string Room = "room-authority";

    internal static void Run(string address, string[] tickets)
    {
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        var options = new ClientOptions { AllowDirectIp = true };
        using var first = new GameClient(options);
        using var second = new GameClient(options);
        first.Connect(address, Room, Convert.FromBase64String(tickets[0]));
        second.Connect(address, Room, Convert.FromBase64String(tickets[1]));
        Until(() => first.State == ClientState.Active && second.State == ClientState.Active, "joining both seats", first, second);
        var priorTick = first.LatestTick;
        Require(first.TryQueueAction(41, [], out _), "Could not close the gameplay gate.");
        var key = new RoomRecordKey("fixture", "gate");
        Until(() => first.LatestTick > priorTick && first.Records.TryGetValue(key, out var gate) && gate.Span.SequenceEqual("true"u8),
            "committing the admission record", first, second);

        using var probe = new GameClient(options);
        CheckFailure(FailureCode.JoinRejected, "match_locked", Convert.FromBase64String(tickets[2]));
        CheckFailure(FailureCode.Unauthorized, null, Convert.FromBase64String(tickets[2]));
        CheckFailure(FailureCode.JoinRejected, null, Convert.FromBase64String(tickets[3]));
        var resumed = second.CopyResumeToken();
        priorTick = second.LatestTick;
        CheckFailure(FailureCode.JoinRejected, "seat_locked", [], resumed);
        Until(() => second.LatestTick > priorTick, "proving the rejected takeover left the original active", first, second);
        Require(second.State == ClientState.Active && resumed.SequenceEqual(second.CopyResumeToken()),
            "Rejected takeover displaced the connected seat.");

        var removed = second.ActorId;
        var payload = new byte[4];
        BinaryPrimitives.WriteUInt32BigEndian(payload, removed);
        Require(first.TryQueueAction(42, payload, out _), "Could not request the world kick.");
        Until(() => second.ServerFailure == FailureCode.Kicked, "receiving the committed kick", first, second);
        Require(second.State == ClientState.Failed && !second.CanResume && second.ServerFailureReason is null,
            "World kick left the victim resumable or advertised a join reason.");
        Until(() => !IsVisible(first, removed), "seeing the kicked actor leave authority", first);
        CheckFailure(FailureCode.ResumeExpired, null, [], resumed);
        Require(first.State == ClientState.Active, "World kick stopped the remaining seat.");
        Console.WriteLine("GNS join policy, consumed ticket, denied takeover, authority kick and expired resume verified.");
        return;

        void CheckFailure(FailureCode code, string? reason, byte[] ticket, byte[]? resume = null)
        {
            probe.Connect(address, Room, ticket, resume ?? []);
            Until(() => probe.State == ClientState.Failed, $"waiting for {code}", first, second, probe);
            Require(probe.ServerFailure == code && probe.ServerFailureReason == reason,
                $"Expected {code}/{reason}, received {probe.ServerFailure}/{probe.ServerFailureReason} ({probe.Error}).");
        }
    }

    private static bool IsVisible(GameClient client, uint actor)
    {
        foreach (var value in client.LatestActors)
            if (value.Id == actor)
                return true;
        return false;
    }

    private static void Until(Func<bool> ready, string operation, params GameClient[] clients)
    {
        var timer = Stopwatch.StartNew();
        while (!ready())
        {
            if (timer.Elapsed > TimeSpan.FromSeconds(4))
                throw new TimeoutException($"Timed out {operation}. {string.Join(", ", clients.Select(client =>
                    $"{client.State}/{client.ServerFailure}/{client.ServerFailureReason}/{client.TransportReason}/{client.Error}"))}");
            foreach (var client in clients)
                client.Update();
            Thread.Sleep(3);
        }
    }

    private static void Require(bool condition, string message)
    {
        if (!condition)
            throw new InvalidOperationException(message);
    }
}
