using System.CommandLine;

namespace Brewlet.Tool;

/// <summary>The command tree. Option names follow <c>brewlet build</c> and <c>brewlet push</c>.</summary>
internal static class Commands
{
    public static RootCommand Create(TextWriter log)
    {
        var executable = new Option<string>("--executable")
        {
            Description = "The brewlet CLI to run (default: brewlet on PATH).",
            DefaultValueFactory = _ => "brewlet",
        };
        var store = new Option<string?>("--store")
        {
            Description = "OCI layout to write and push (default: the CLI's .brewlet/images/<REF>).",
        };
        var verbose = new Option<bool>("--verbose")
        {
            Description = "Print each brewlet command before it runs.",
        };

        var root = new RootCommand(
            "Package framework-dependent 'dotnet publish' output as a Brewlet application image.");
        root.Subcommands.Add(Build(executable, store, verbose, log));
        root.Subcommands.Add(Push(executable, store, verbose, log));
        return root;
    }

    private static Command Build(Option<string> executable, Option<string?> store, Option<bool> verbose, TextWriter log)
    {
        var image = new Argument<string>("REF") { Description = "Image reference, such as registry.example.com/apps/api:v1." };
        var publishDirectory = new Option<string>("--publish-dir")
        {
            Description = "Output of 'dotnet publish --self-contained false'.",
            Required = true,
        };
        var platforms = new Option<string[]>("--platform")
        {
            Description = "OS/ARCH[/VARIANT] to build for; required, repeat for a multi-platform image.",
            Required = true,
            Arity = ArgumentArity.OneOrMore,
        };
        var entry = new Option<string?>("--entry")
        {
            Description = "Entry assembly name when the publish directory holds several applications.",
        };
        var launch = new Option<string?>("--launch")
        {
            Description = "An authoritative, hand-written launch.json instead of the generated one.",
        };
        var command = new Option<string[]>("--command")
        {
            Description = "Launch command token after the runtime ENTRYPOINT (repeatable; default none).",
        };
        var arguments = new Option<string[]>("--arg")
        {
            Description = "Application argument after the entry assembly (repeatable).",
        };
        var workingDirectory = new Option<string>("--working-dir")
        {
            Description = "Absolute working directory of the process.",
            DefaultValueFactory = _ => LaunchDescriptor.AppRoot,
        };
        var environment = new Option<string[]>("--env")
        {
            Description = "NAME=VALUE environment default stored in the image (repeatable; never a secret).",
        };
        var result = new Option<string?>("--result") { Description = "Also write the CLI's JSON build result here." };

        var build = new Command("build", "Stage the publish output as /app layers and run 'brewlet build'.")
        {
            image, publishDirectory, platforms, entry, launch, command, arguments, workingDirectory,
            environment, result, store, executable, verbose,
        };
        build.SetAction(parse =>
        {
            var launchFile = parse.GetValue(launch);
            var process = new ProcessOptions(
                parse.GetValue(command) ?? [],
                parse.GetValue(arguments) ?? [],
                parse.GetValue(workingDirectory)!,
                LaunchDescriptor.ParseEnvironment(parse.GetValue(environment) ?? []));
            if (launchFile is not null && !IsDefault(process))
            {
                throw new ProducerException(
                    "--launch is authoritative: drop --command, --arg, --working-dir and --env, or drop --launch");
            }

            var request = new BuildRequest(
                parse.GetValue(image)!,
                parse.GetValue(publishDirectory)!,
                parse.GetValue(platforms)!,
                parse.GetValue(entry),
                launchFile,
                process,
                parse.GetValue(store),
                parse.GetValue(result));
            return Producer.Build(request, parse.GetValue(executable)!, parse.GetValue(verbose), log);
        });
        return build;
    }

    private static Command Push(Option<string> executable, Option<string?> store, Option<bool> verbose, TextWriter log)
    {
        var image = new Argument<string>("REF") { Description = "The reference 'dotnet brewlet build' wrote." };
        var pushResult = new Option<string?>("--push-result") { Description = "Also write the CLI's JSON push result here." };
        var insecure = new Option<bool>("--insecure") { Description = "Explicitly permit plain HTTP to the registry." };
        var push = new Command("push", "Upload the layout 'dotnet brewlet build' wrote, unchanged, with 'brewlet push'.")
        {
            image, pushResult, insecure, store, executable, verbose,
        };
        push.SetAction(parse => Producer.Push(
            parse.GetValue(image)!,
            parse.GetValue(store),
            parse.GetValue(pushResult),
            parse.GetValue(insecure),
            parse.GetValue(executable)!,
            parse.GetValue(verbose),
            log));
        return push;
    }

    private static bool IsDefault(ProcessOptions process) =>
        process.Command.Count == 0 && process.Arguments.Count == 0 && process.Environment.Count == 0
        && process.WorkingDirectory == LaunchDescriptor.AppRoot;
}
