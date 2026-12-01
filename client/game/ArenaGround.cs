using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class ArenaGround : Node2D
{
    [Export] public Texture2D Courtyard { get; set; } = null!;
    private bool _expedition;
    private BackendMap? _map;
    private IReadOnlyList<BackendMapBlocker> _collision = [];
    private BackendPortal[] _portals = [];
    private BackendWorldObject[] _worldObjects = [];
    private BackendCollectionNode[] _collections = [];
    private BackendFurniture[] _furniture = [];
    private Position? _furniturePreview;
    private BackendLoot[] _loot = [];
    private Position[] _lootPreviews = [];
    private BackendQuestReach? _questGoal;
    private BackendDungeonRewardPoint? _rewardStation;

    internal void SetExpedition(bool active, BackendMap? map)
    {
        _expedition = active;
        _map = map;
        _collision = [];
        _portals = [];
        _worldObjects = [];
        _collections = [];
        _furniture = [];
        _furniturePreview = null;
        _loot = [];
        _lootPreviews = [];
        _questGoal = null;
        _rewardStation = null;
        QueueRedraw();
    }

    internal void SetDungeonRewardPoint(BackendDungeonRewardPoint? station)
    {
        if (_rewardStation == station)
            return;
        _rewardStation = station;
        QueueRedraw();
    }

    internal void SetQuestGoal(BackendQuestReach? goal)
    {
        if (_questGoal == goal)
            return;
        _questGoal = goal;
        QueueRedraw();
    }

    internal void SetCollision(IReadOnlyList<BackendMapBlocker> collision)
    {
        _collision = collision;
        QueueRedraw();
    }

    internal void SetPortals(BackendPortal[] portals)
    {
        _portals = portals;
        QueueRedraw();
    }

    internal void SetLoot(BackendLoot[] drops)
    {
        if (_loot.SequenceEqual(drops))
            return;
        _loot = drops;
        QueueRedraw();
    }

    internal void SetLootPreviews(Position[] positions)
    {
        _lootPreviews = positions;
        QueueRedraw();
    }

    internal void SetWorldObjects(BackendWorldObject[] objects)
    {
        if (_worldObjects.SequenceEqual(objects))
            return;
        _worldObjects = objects;
        QueueRedraw();
    }

    internal void SetCollections(BackendCollectionNode[] nodes)
    {
        if (_collections.SequenceEqual(nodes))
            return;
        _collections = nodes;
        QueueRedraw();
    }

    internal void SetFurniture(BackendFurniture[] furniture)
    {
        if (_furniture.SequenceEqual(furniture))
            return;
        _furniture = furniture;
        QueueRedraw();
    }

    internal void SetFurniturePreview(Position? preview)
    {
        if (_furniturePreview == preview)
            return;
        _furniturePreview = preview;
        QueueRedraw();
    }

    public override void _Draw()
    {
        if (_expedition)
        {
            if (_map is { } map)
                DrawMap(map);
            else
                DrawExpedition();
            if (_rewardStation is { } station)
            {
                var center = Project(station.Position);
                var gold = new Color("#ffe29f");
                DrawCircle(center, 18, new Color("#674b41"));
                DrawRect(new Rect2(center - new Vector2(9, 6), new Vector2(18, 12)), gold);
                DrawLine(center - new Vector2(0, 6), center + new Vector2(0, 6), new Color("#80563c"), 2);
            }
            if (_questGoal is { } goal)
            {
                var center = ArenaClient.Project(goal.Position.X, goal.Position.Z);
                var tint = new Color("#ffe5a1");
                DrawCircle(center, 18, new Color("#48462e"));
                DrawArc(center, 15, 0, MathF.Tau, 32, tint, 3, true);
                DrawCircle(center, 4, tint);
            }
            return;
        }
        DrawRect(new Rect2(-9600, -9600, 19200, 19200), new Color(0.77f, 0.72f, 0.59f));
        DrawTextureRect(Courtyard, new Rect2(-563, -430, 1372, 915), false);
    }

    private static Vector2 Project(Position p) => ArenaClient.Project(p.X, p.Z);

    private static Rect2 Project(BackendMapRect region)
    {
        var start = Project(region.Min);
        return new Rect2(start, Project(region.Max) - start);
    }

    private void DrawMap(BackendMap map)
    {
        var bounds = Project(map.Bounds);
        var ground = map.Indoor ? new Color("#726d62") : new Color("#a4bc7d");
        var edge = map.Indoor ? new Color("#453f39") : new Color("#537449");
        DrawRect(bounds, ground);
        if (map.Indoor)
        {
            for (var x = bounds.Position.X + 48; x < bounds.End.X; x += 48)
                DrawLine(new Vector2(x, bounds.Position.Y), new Vector2(x, bounds.End.Y), edge.Lightened(0.28f), 1);
        }
        else
        {
            var random = new System.Random(6753);
            for (var index = 0; index < 95; index++)
            {
                var point = bounds.Position + new Vector2((float)random.NextDouble() * bounds.Size.X,
                    (float)random.NextDouble() * bounds.Size.Y);
                DrawCircle(point, random.Next(5, 26), ground.Darkened(0.11f));
            }
            var camp = Project(map.Camp);
            DrawTextureRect(Courtyard, new Rect2(camp - new Vector2(134, 90), new Vector2(268, 180)), false);
        }

        var portalColor = new Color("#9de2d9");
        foreach (var portal in _portals)
        {
            var position = Project(portal.Position);
            DrawCircle(position, 31, edge);
            DrawArc(position, 28, MathF.PI, MathF.Tau, 24, portalColor, 5, true);
            DrawLine(position + new Vector2(-24, 19), position + new Vector2(24, 19), portalColor, 3, true);
        }
        foreach (var obstacle in _collision)
        {
            var area = Project(obstacle.Bounds);
            var surface = obstacle.Mechanism is null ? edge : new Color("#8a6947");
            DrawRect(area, surface);
            if (area.Size.X > 8 && area.Size.Y > 8)
                DrawRect(area.Grow(-4), surface.Lightened(0.25f), false, 3);
        }
        foreach (var item in _worldObjects)
        {
            var position = Project(item.Position);
            var light = item.Active ? new Color("#e7ffd1") : new Color("#eee0a2");
            DrawCircle(position, 18, edge);
            DrawArc(position, 14, 0, MathF.Tau, 24, light, 2, true);
            DrawCircle(position, item.Active ? 9 : 3, light);
        }
        foreach (var node in _collections)
        {
            var position = Project(node.Position);
            if (node.Kind == "chest")
            {
                DrawRect(new Rect2(position - new Vector2(13, 9), new Vector2(26, 18)), edge);
                var latch = node.Locked ? new Color("#b27562") : node.Ready ? new Color("#e9cb77") : edge.Lightened(0.25f);
                DrawLine(position - new Vector2(9, 0), position + new Vector2(9, 0), latch, 3, true);
            }
            else
            {
                var leaves = node.Ready ? new Color("#b4e8a7") : edge.Lightened(0.25f);
                DrawLine(position + new Vector2(0, 10), position + new Vector2(0, -6), edge, 3, true);
                DrawCircle(position + new Vector2(-5, -3), 5, leaves);
                DrawCircle(position + new Vector2(5, -6), 5, leaves);
            }
        }
        foreach (var item in _furniture)
            DrawFurniture(Project(item.Position), item.Heading, 1);
        if (_furniturePreview is { } preview)
            DrawFurniture(Project(preview), 0, 0.48f);
        foreach (var drop in _loot)
        {
            var position = Project(drop.Position);
            DrawCircle(position, 12, new Color("#443a23"));
            DrawColoredPolygon([
                position + new Vector2(0, -14), position + new Vector2(10, 0),
                position + new Vector2(0, 14), position + new Vector2(-10, 0),
            ], new Color("#f6d774"));
        }
        foreach (var point in _lootPreviews)
        {
            var position = Project(point);
            var tint = new Color(1, 0.83f, 0.43f, 0.65f);
            DrawLine(position + new Vector2(0, -18), position + new Vector2(0, -4), tint, 2, true);
            DrawArc(position, 10, 0, MathF.Tau, 20, tint, 2, true);
        }
        DrawRect(bounds, edge, false, 9);
    }

    private void DrawFurniture(Vector2 position, int heading, float opacity)
    {
        var pot = new Color("#b58360") { A = opacity };
        var leaves = new Color("#80bc7e") { A = opacity };
        DrawRect(new Rect2(position - new Vector2(10, 5), new Vector2(20, 17)), pot);
        var stem = new Vector2(7, 0).Rotated(Mathf.DegToRad(heading));
        DrawCircle(position + stem - new Vector2(0, 7), 8, leaves);
        DrawCircle(position - stem - new Vector2(0, 8), 7, leaves);
    }

    private void DrawExpedition()
    {
        var bounds = new Rect2(-2952, -1335, 5904, 2670);
        DrawRect(bounds, new Color(0.63f, 0.72f, 0.47f));
        var shade = new Color(0.41f, 0.55f, 0.35f);
        var random = new System.Random(6753);
        for (var i = 0; i < 95; i++)
        {
            var position = new Vector2(random.Next(-2800, 2800), random.Next(-1200, 1200));
            DrawCircle(position, random.Next(14, 70), shade);
        }
        Vector2[] trail = [new(-2840, 750), new(-1860, 310), new(-1040, 510), new(-620, 110),
            new(0, 0), new(780, 160), new(1430, -210), new(2090, 90), new(2850, -520)];
        DrawPolyline(trail, new Color(0.79f, 0.72f, 0.52f), 88, true);
        DrawTextureRect(Courtyard, new Rect2(-365, -240, 740, 493), false);
        DrawRect(bounds, shade, false, 12);
    }
}
