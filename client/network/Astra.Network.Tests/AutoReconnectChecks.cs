using System.Diagnostics;
using Astra.Network;
using FailureCode = Astra.Network.Wire.FailureCode;

internal static class AutoReconnectChecks
{
    private static readonly ClientOptions Options = new()
    {
        AllowDirectIp = true,
        RoomIdleTimeout = TimeSpan.FromMilliseconds(500),
        PingInterval = TimeSpan.FromMilliseconds(250),
        Reconnect = new ReconnectPolicy
        {
            InitialDelay = TimeSpan.FromMilliseconds(100),
            MaxDelay = TimeSpan.FromMilliseconds(200),
            AttemptTimeout = TimeSpan.FromMilliseconds(500),
            MaxDuration = TimeSpan.FromSeconds(4),
            MaxAttempts = 2,
        },
    };

    internal static void Run(string address)
    {
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        CheckCanceledPreparation(address);
        CheckExpiredSeat(address);
        CheckRetryBudget(address);
        CheckReplacedConnection(address);
        CheckFirstJoinFailure(address);
        CheckNativeTimeout(address);
        Console.WriteLine("Live UDP automatic recovery stopped on cancellation, expiry, attempt exhaustion, seat replacement and failed first join.");
    }

    private static void CheckCanceledPreparation(string address)
    {
        var preparing = 0;
        CancellationToken preparationToken = default;
        Task? preparation = null;
        using var client = new GameClient(Options, prepareReconnect: stop =>
        {
            preparing++;
            preparationToken = stop;
            return preparation = Task.Delay(Timeout.InfiniteTimeSpan, stop);
        });
        Join(client, address, "reconnect-cancel");
        Until(() => preparation is not null, "starting the reconnect preparation", client);
        Check(client.IsReconnecting && preparing == 1 && !preparationToken.IsCancellationRequested,
            "The reconnect preparation did not start with a live cancellation token.");
        client.Disconnect();
        Until(() => preparation is { IsCanceled: true }, "canceling the preparation hook", client);
        ConfirmStopped(client);
        Check(preparationToken.IsCancellationRequested && preparing == 1 && client.State == ClientState.Disconnected && client.CanResume,
            "Explicit disconnect left an automatic reconnect running.");
    }

    private static void CheckExpiredSeat(string address)
    {
        var policy = Options.Reconnect! with
        {
            InitialDelay = TimeSpan.FromMilliseconds(900),
            MaxDelay = TimeSpan.FromMilliseconds(900),
        };
        using var client = new GameClient(Options with { Reconnect = policy });
        Join(client, address, "reconnect-expired");
        Until(() => client.ServerFailure == FailureCode.ResumeExpired, "receiving the expired-seat response", client);
        ConfirmStopped(client);
        Check(client.State == ClientState.Failed && client.ReconnectAttempts == 1 && !client.CanResume,
            "An expired seat restarted automatic recovery.");
    }

    private static void CheckRetryBudget(string address)
    {
        using var client = new GameClient(Options);
        Join(client, address, "reconnect-budget");
        Until(() => client.IsReconnecting, "entering bounded automatic recovery", client);
        Until(() => !client.IsReconnecting, "ending recovery after dropped resume welcomes", client);
        ConfirmStopped(client);
        Check(client.ReconnectAttempts == 2 && client.CanResume,
            "The reconnect loop exceeded or skipped its attempt budget or discarded the manual resume credential.");
    }

    private static void CheckReplacedConnection(string address)
    {
        const int applicationClosed = 1000;
        const string room = "reconnect-replaced";
        using var original = new GameClient(Options);
        using var successor = new GameClient(Options);
        Join(original, address, room);
        successor.Connect(address, room, [], original.CopyResumeToken());
        Until(() => successor.State == ClientState.Active && original.TransportReason == applicationClosed,
            "moving the seat to the replacement connection", original, successor);
        ConfirmStopped(original, successor);
        Check(original.ReconnectAttempts == 0 && !original.CanResume && successor.State == ClientState.Active && successor.ActorId == original.ActorId &&
            successor.Epoch == original.Epoch, "A replaced connection tried to take the same seat back.");
    }

    private static void CheckFirstJoinFailure(string address)
    {
        using var client = new GameClient(Options);
        client.Connect(address, "reconnect-missing", "player"u8);
        Until(() => client.ServerFailure == FailureCode.RoomNotFound, "receiving the missing-room response", client);
        ConfirmStopped(client);
        Check(client.State == ClientState.Failed && client.ReconnectAttempts == 0 && !client.CanResume,
            "A failed first join attempted to reconnect without a seat.");
    }

    private static void CheckNativeTimeout(string address)
    {
        using var client = new GameClient(Options with { RoomIdleTimeout = TimeSpan.Zero });
        Join(client, address, "reconnect-native-timeout");
        var actor = client.ActorId;
        var epoch = client.Epoch;
        var token = client.CopyResumeToken();
        NativeTransport.SetTestConditions(0, 0, 10_000);
        try
        {
            Until(() => client.IsReconnecting, "detecting a native timeout under complete send loss", client);
            Check(client.TransportReason is 4001 or 5003 && !client.RoomTimedOut,
                $"Native packet loss produced the wrong disconnect cause ({client.TransportReason}).");
            Console.WriteLine($"Native GNS timeout {client.TransportReason} entered automatic recovery.");
        }
        finally { NativeTransport.SetTestConditions(0, 0, 0); }
        Until(() => client.State == ClientState.Active && !client.IsReconnecting, "resuming after a native timeout", client);
        Check(client.ActorId == actor && client.Epoch == epoch && client.CopyResumeToken().SequenceEqual(token),
            "A native timeout replaced the original seat.");
    }

    private static void Join(GameClient client, string address, string room)
    {
        client.Connect(address, room, "player"u8);
        Until(() => client.State == ClientState.Active, "joining " + room, client);
    }

    private static void Until(Func<bool> condition, string operation, params GameClient[] clients)
    {
        var timer = Stopwatch.StartNew();
        while (!condition())
        {
            if (timer.Elapsed > TimeSpan.FromSeconds(7))
                throw new TimeoutException($"{operation}: {clients[0].State}, {clients[0].ServerFailure}, {clients[0].Error}.");
            Pump(clients);
        }
    }

    private static void ConfirmStopped(params GameClient[] clients)
    {
        var timer = Stopwatch.StartNew();
        while (timer.ElapsedMilliseconds < 350)
        {
            Pump(clients);
            Check(!clients[0].IsReconnecting && clients[0].State is ClientState.Disconnected or ClientState.Failed,
                "A terminal connection resumed automatic recovery.");
        }
    }

    private static void Pump(GameClient[] clients)
    {
        foreach (var client in clients)
            client.Update();
        Thread.Sleep(5);
    }

    private static void Check(bool condition, string message)
    {
        if (!condition)
            throw new InvalidOperationException(message);
    }
}
