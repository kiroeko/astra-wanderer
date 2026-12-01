using Astra.Network;
using Astra.Network.Wire;

internal static class SpatialChecks
{
    internal static async Task RunAsync(string host)
    {
        using var deadline = new CancellationTokenSource(TimeSpan.FromSeconds(20));
        var stop = deadline.Token;
        using var api = new BackendClient(host);
        var account = Environment.GetEnvironmentVariable("ASTRA_SKYWAY_USERNAME") ?? throw new InvalidOperationException("The Skyway fixture requires a player account.");
        var password = Environment.GetEnvironmentVariable("ASTRA_SKYWAY_PASSWORD") ?? throw new InvalidOperationException("The Skyway fixture requires a player password.");
        await api.LoginAsync(account, password, stop);
        var character = (await api.CharactersAsync(stop)).Single();
        var room = await api.CreateRoomAsync("Spatial placement", "skyway", false, stop);
        var grant = await api.ReserveAsync(room.Id, character.Id, stop);
        var map = grant.Map ?? throw new InvalidOperationException("Skyway did not supply map metadata.");
        var scene = map.Spatial ?? throw new InvalidOperationException("Skyway did not supply a 3D scene set.");
        var directory = await api.FetchSceneIndexAsync(map, stop);
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        using var index = new SpatialOctree(scene.Bounds, directory.Chunks.Select(chunk => chunk.Bounds).ToArray());
        VerifyIndex(index, directory);
        using var client = new GameClient(new ClientOptions { AllowDirectIp = grant.Room.Node.DirectIp },
            movement: (state, _) => state.Position);
        client.Connect(grant.Room.Node.Udp, grant.Room.Id, grant.GetTicketBytes());
        await Wait(() => client.State == ClientState.Active, "join live Skyway");

        var before = new Position(12_200, 0);
        await Move(before);
        var crossing = new Position(19_500, 0);
        var oldAck = client.LastMoveAcknowledged;
        PoseCorrection rejected = default;
        await Wait(() => client.LastMoveAcknowledged > oldAck && client.TryTakePoseCorrection(out rejected),
            "authority correction for a path across the locked vault", crossing);
        if (rejected.Accepted != before || rejected.Proposed != crossing || rejected.SnapshotTick == 0 || Self().Position != before)
            throw new InvalidOperationException("The room installed an unauthorized position.");

        var airborne = new Position(15_000, 0) { Y = 12_000 };
        await Move(before with { Y = airborne.Y });
        await Move(airborne);
        var vault = scene.Vaults![0];
        await Move(new(vault.Key.X, vault.Key.Z) { Y = airborne.Y });
        await Move(new(vault.Key.X, vault.Key.Z) { Y = vault.Key.Y });
        var key = await Inspect();
        if (key.Code != ResultCode.Applied || key.Payload.Length != 1 || key.Payload.Span[0] != 1)
            throw new InvalidOperationException("The vault key was not granted.");
        var resumePose = new Position(vault.Key.X, vault.Key.Z) { Y = airborne.Y };
        await Move(resumePose);
        var originalActor = client.ActorId;
        var epoch = client.Epoch;
        client.Reconnect();
        await Wait(() => client.State == ClientState.Active, "resume the airborne seat");
        if (client.ActorId != originalActor || client.Epoch != epoch || Self().Position != resumePose)
            throw new InvalidOperationException("The airborne seat did not resume at its accepted XYZ.");
        await Move(new(vault.Chest.X, vault.Chest.Z) { Y = vault.Chest.Y });
        var chest = await Inspect();
        if (chest.Code != ResultCode.Applied || chest.Payload.Length != 1 || chest.Payload.Span[0] != 2 ||
            (await Inspect()).Code != ResultCode.Rejected)
            throw new InvalidOperationException("The vault did not settle exactly once.");
        Console.WriteLine("SKYWAY_GNS_PASS");

        ActorState Self() => client.TryAuthoritativeActor(client.ActorId, out var actor) ? actor : default;

        async Task Move(Position pose) =>
            await Wait(() => Self().Position == pose, $"acknowledge XYZ {pose}", pose);

        async Task<ActionReceipt> Inspect()
        {
            var requested = client.RequestAsync(2, new byte[4], TimeSpan.FromSeconds(3), stop);
            await Wait(() => requested.IsCompleted, "keyed vault receipt");
            return await requested;
        }

        async Task Wait(Func<bool> done, string label, Position? pose = null)
        {
            var expires = DateTime.UtcNow + TimeSpan.FromSeconds(6);
            while (!done())
            {
                stop.ThrowIfCancellationRequested();
                if (DateTime.UtcNow >= expires || client.State is ClientState.Failed or ClientState.Disconnected)
                    throw new InvalidOperationException($"Could not {label}. {client.State} {client.Error}");
                client.TryTakePoseCorrection(out _);
                if (pose is { } point)
                    client.UpdatePose(point);
                else
                    client.Update();
                await Task.Delay(3, stop);
            }
        }
    }

    private static void VerifyIndex(SpatialOctree index, BackendSceneIndex directory)
    {
        var below = index.Query(new(new(0, 0, 0), new(0, 0, 0))).ToArray();
        var above = index.Query(new(new(0, 4_000, 0), new(0, 4_000, 0))).ToArray();
        if (below.Length != 1 || above.Length != 1 || directory.Chunks[below[0]].Id != "floor" ||
            directory.Chunks[above[0]].Id != "bridge")
            throw new InvalidOperationException("The shared octree did not separate overlapping scene layers.");
    }
}
