using Astra.Network;

internal static class RoomMembershipChecks
{
    internal static async Task RunAsync(string firstOrigin, string secondOrigin)
    {
        using var budget = new CancellationTokenSource(TimeSpan.FromSeconds(20));
        var stop = budget.Token;
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        using var creator = new BackendClient(firstOrigin);
        var (username, password, owner) = await RegisterAsync(creator, "Owner", stop: stop);
        var room = await creator.CreateRoomAsync("SDK membership", "arena", true, stop);
        try
        {
            var authority = new Uri(room.Node.Api);
            var first = new Uri(firstOrigin);
            var second = new Uri(secondOrigin);
            if (first == second || (authority != first && authority != second))
                throw new InvalidDataException("Membership fixture needs two distinct participating hosts.");
            using var viewer = new BackendClient(authority == first ? secondOrigin : firstOrigin);
            using var other = new BackendClient(authority.ToString());
            await viewer.LoginAsync(username, password, stop);
            var (_, _, peer) = await RegisterAsync(other, "Peer", stop: stop);
            var grant = await viewer.ReserveAsync(room.Id, owner.Id, stop);
            try
            {
                await using var pending = viewer.RoomMembershipAsync(room.Id, owner.Id, stop).GetAsyncEnumerator();
                await pending.MoveNextAsync();
                throw new InvalidDataException("A reservation was accepted as an authoritative room member.");
            }
            catch (BackendException error) when (error.Code == "forbidden") { }

            using var ownerSeat = await RoomTestClient.ConnectAsync(viewer, grant, TimeSpan.FromSeconds(5), stop);
            await using var observations = viewer.RoomMembershipAsync(room.Id, owner.Id, stop).GetAsyncEnumerator();
            var roster = new BackendRoomMembershipRoster();
            var baseline = await Next<BackendRoomMembershipUpdate.Snapshot>(observations);
            roster.Apply(baseline);
            if (roster.RoomId != room.Id || roster.Self is not { State: BackendRoomSeatState.Connected } self ||
                self.CharacterId != owner.Id || roster.Epoch == 0 || roster.Members.Count != 0)
                throw new InvalidDataException("The initial forwarded roster did not include exactly the local seat.");

            using var peerSeat = await RoomTestClient.ConnectAsync(other, await other.ReserveAsync(room.Id, peer.Id, stop),
                TimeSpan.FromSeconds(5), stop);
            var joined = await Next<BackendRoomMembershipUpdate.Changes>(observations);
            roster.Apply(joined);
            if (joined.Joins.Length != 1 || roster.Members.Single().CharacterId != peer.Id)
                throw new InvalidDataException("The roster did not report the new real GNS seat.");

            await other.LeaveAsync(room.Id, peer.Id, stop);
            var left = await Next<BackendRoomMembershipUpdate.Changes>(observations);
            roster.Apply(left);
            if (left.Leaves.Length != 1 || left.Leaves[0] != joined.Joins[0] || roster.Members.Count != 0)
                throw new InvalidDataException("The roster did not remove the original peer actor.");

            await creator.CloseRoomAsync(room.Id, stop);
            var revoked = await Next<BackendRoomMembershipUpdate.Revoked>(observations);
            roster.Apply(revoked);
            if (revoked.Reason != "room_closed" || roster.Self is not null || roster.Epoch != 0 ||
                await observations.MoveNextAsync())
                throw new InvalidDataException("Room close did not revoke and clear the roster.");
        }
        finally
        {
            using var cleanup = new CancellationTokenSource(TimeSpan.FromSeconds(4));
            try { await creator.CloseRoomAsync(room.Id, cleanup.Token); }
            catch (BackendException error) when (error.Code == "not_found") { }
        }
        Console.WriteLine("Managed room membership verified through a different HTTP host with two actual GNS clients.");
    }

    private static async Task<(string Username, string Password, BackendCharacter Character)> RegisterAsync(
        BackendClient client, string name, CancellationToken stop)
    {
        var username = Guid.NewGuid().ToString("N");
        var password = Guid.NewGuid().ToString("N");
        await client.RegisterAsync(username, name, password, stop: stop);
        await client.LoginAsync(username, password, stop);
        return (username, password, await client.CreateCharacterAsync(name, "vanguard", stop));
    }

    private static async Task<T> Next<T>(IAsyncEnumerator<BackendRoomMembershipUpdate> events)
        where T : BackendRoomMembershipUpdate =>
        await events.MoveNextAsync() && events.Current is T update ? update :
            throw new InvalidDataException($"Expected authoritative room event {typeof(T).Name}, got {events.Current}.");
}
