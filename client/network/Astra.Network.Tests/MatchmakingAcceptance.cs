using System.Diagnostics;
using Astra.Network;

internal static class MatchmakingAcceptance
{
    internal static async Task<BackendGrant[]> MatchEightAsync(string origin, string mode,
        IReadOnlyList<BackendClient> clients, IReadOnlyList<string> characterIds, CancellationToken stop)
    {
        const int partySize = 4;
        if (clients.Count != 2 * partySize || characterIds.Count != clients.Count)
            throw new ArgumentException("The matchmaking scenario requires two parties of four.");

        async Task<BackendParty> PrepareParty(int first)
        {
            var leader = clients[first];
            var party = await leader.CreatePartyAsync(partySize, stop);
            for (var index = first; index < first + partySize; index++)
            {
                var player = clients[index];
                if (index != first)
                {
                    var invite = await leader.InviteAsync(party.Id, player.Session!.Id, stop);
                    await player.AcceptInviteAsync(invite, stop);
                }
                await player.HeartbeatAsync(stop);
                await player.ReadyAsync(party.Id, characterIds[index], true, stop);
            }
            return party;
        }

        var parties = await Task.WhenAll(PrepareParty(0), PrepareParty(partySize));
        using var solo = new BackendClient(origin);
        var username = Guid.NewGuid().ToString("N");
        var password = Guid.NewGuid().ToString("N");
        await solo.RegisterAsync(username, "Solo explorer", password, stop: stop);
        await solo.LoginAsync(username, password, stop);
        var template = (await solo.TemplatesAsync(stop)).First();
        var spare = await solo.CreateCharacterAsync("Solo explorer", template.Key, stop);

        var options = new BackendMatchOptions(Region: "expedition-check", MinPlayers: clients.Count);
        var first = await clients[0].MatchAsync(mode, parties[0].Id, "", stop: stop, options: options);
        var middle = await solo.MatchAsync(mode, "", spare.Id, stop: stop, options: options);
        if (first.State != "queued" || middle.State != "queued")
            throw new InvalidOperationException("A partial party entered a full eight-seat match.");
        var queues = await solo.MatchQueuesAsync(stop);
        if (queues.SampledAt == default || !queues.Queues.Any(queue => queue.Mode == mode &&
                queue.QueuedGroups >= 2 && queue.OldestQueueSeconds is >= 0))
            throw new InvalidOperationException("The queue summary did not report the waiting groups.");
        await clients[partySize].MatchAsync(mode, parties[1].Id, "", stop: stop, options: options);

        var wait = Stopwatch.StartNew();
        BackendMatch[] statuses;
        while (true)
        {
            statuses = await Task.WhenAll(clients.Select(client => client.CurrentMatchAsync(stop)));
            if (statuses.All(status => status.Grant is not null))
                break;
            if (wait.Elapsed >= TimeSpan.FromSeconds(10))
                throw new TimeoutException("Eight match grants did not arrive: " +
                    string.Join(", ", statuses.Select(status => status.State)));
            await Task.Delay(50, stop);
        }
        var grants = statuses.Select(status => status.Grant!).ToArray();
        if (grants.Any(grant => grant.Room.Id != grants[0].Room.Id || grant.Room.Mode != mode) ||
            !grants.Select(grant => grant.CharacterId).SequenceEqual(characterIds) ||
            grants.Select(grant => grant.Ticket).Distinct().Count() != clients.Count)
            throw new InvalidOperationException("The two parties did not receive eight distinct seats in the same room.");
        if ((await solo.CurrentMatchAsync(stop)).State != "queued")
            throw new InvalidOperationException("Matching the two parties consumed the waiting solo ticket.");
        await solo.CancelMatchAsync(stop);
        if ((await solo.CurrentMatchAsync(stop)).State != "idle")
            throw new InvalidOperationException("The unmatched player could not leave the queue.");
        Console.WriteLine("HTTP matchmaking 4 / 1 / 4: both four-player parties received the same room; solo stayed queued.");
        return grants;
    }
}
