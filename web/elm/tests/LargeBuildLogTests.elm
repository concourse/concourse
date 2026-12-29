module LargeBuildLogTests exposing (all)

import Application.Application as Application
import Array
import Build.Output.Models exposing (OutputModel)
import Build.Output.Output as Output
import Build.StepTree.Models as STModels exposing (BuildEvent(..))
import Common
import Concourse
import Concourse.BuildStatus exposing (BuildStatus(..))
import Data
import Dict
import Expect
import HoverState
import Html.Attributes as Attr
import Message.Callback as Callback
import Message.Effects exposing (Effect(..))
import Message.Message exposing (DomID(..), Message(..))
import Message.TopLevelMessage exposing (TopLevelMessage(..))
import Routes
import Test exposing (Test, describe, test)
import Test.Html.Event as Event
import Test.Html.Query as Query
import Test.Html.Selector exposing (attribute, class, containing, tag, text)
import Time


eventsUrl : String
eventsUrl =
    "http://localhost:8080/api/v1/builds/1/events"


loaded : OutputModel
loaded =
    Output.init Routes.HighlightNothing (Data.jobBuild BuildStatusFailed)
        |> Tuple.first
        |> Output.planAndResourcesFetched 1
            ( { id = "plan", step = Concourse.BuildStepTask "step" }
            , { inputs = [], outputs = [] }
            )
        |> Tuple.first


logOfSize : Int -> STModels.BuildEventEnvelope
logOfSize size =
    { url = eventsUrl
    , data = Log { source = "stdout", id = "plan" } (String.repeat size "x") Nothing
    }


receive : List STModels.BuildEventEnvelope -> OutputModel -> OutputModel
receive envelopes =
    Output.handleEnvelopes envelopes >> Tuple.first


logLines : OutputModel -> Maybe Int
logLines model =
    model.steps
        |> Maybe.andThen (\st -> Dict.get "plan" st.steps)
        |> Maybe.map (.log >> .lines >> Array.length)


view : OutputModel -> Query.Single Message
view model =
    Output.view { timeZone = Time.utc, hovered = HoverState.NoHover } model
        |> Query.fromHtml


notice : List Test.Html.Selector.Selector
notice =
    [ class "large-log-notice" ]


clickRenderAnyway : Application.Model -> List Effect
clickRenderAnyway =
    Application.update (Update (Click RenderLargeLogButton)) >> Tuple.second


all : Test
all =
    describe "large build logs"
        [ test "renders a log at the threshold" <|
            \_ ->
                loaded
                    |> receive [ logOfSize Output.largeLogThreshold ]
                    |> Expect.all
                        [ logLines >> Expect.equal (Just 1)
                        , view >> Query.hasNot notice
                        ]
        , test "does not render a log over the threshold" <|
            \_ ->
                loaded
                    |> receive [ logOfSize (Output.largeLogThreshold + 1) ]
                    |> Expect.all
                        [ logLines >> Expect.equal (Just 0)
                        , view >> Query.has notice
                        ]
        , test "discards rendered lines once later batches cross the threshold" <|
            \_ ->
                loaded
                    |> receive [ logOfSize Output.largeLogThreshold ]
                    |> receive [ logOfSize 1 ]
                    |> receive [ logOfSize 1 ]
                    |> logLines
                    |> Expect.equal (Just 0)
        , test "ignores events from another stream when measuring" <|
            \_ ->
                let
                    envelope =
                        logOfSize (Output.largeLogThreshold + 1)
                in
                loaded
                    |> receive [ { envelope | url = "http://localhost:8080/api/v1/builds/2/events" } ]
                    |> view
                    |> Query.hasNot notice
        , test "keeps updating step state while the log is withheld" <|
            \_ ->
                loaded
                    |> receive
                        [ logOfSize (Output.largeLogThreshold + 1)
                        , { url = eventsUrl
                          , data =
                                FinishTask { source = "", id = "plan" } 1 (Time.millisToPosix 0)
                          }
                        ]
                    |> .steps
                    |> Maybe.andThen (\st -> Dict.get "plan" st.steps)
                    |> Maybe.andThen .exitStatus
                    |> Expect.equal (Just 1)
        , test "links to the raw log" <|
            \_ ->
                loaded
                    |> receive [ logOfSize (Output.largeLogThreshold + 1) ]
                    |> view
                    |> Query.find [ tag "a", containing [ text "download raw log" ] ]
                    |> Query.has
                        [ attribute <| Attr.href "/api/v1/builds/1/events?format=text"
                        , attribute <| Attr.download "build-1.log"
                        ]
        , test "offers to render anyway" <|
            \_ ->
                loaded
                    |> receive [ logOfSize (Output.largeLogThreshold + 1) ]
                    |> view
                    |> Query.find [ tag "button", containing [ text "render anyway" ] ]
                    |> Event.simulate Event.click
                    |> Event.expect (Click RenderLargeLogButton)
        , test "render anyway reloads the stream" <|
            \_ ->
                loaded
                    |> receive [ logOfSize (Output.largeLogThreshold + 1) ]
                    |> Output.renderLargeLog
                    |> Tuple.second
                    |> Expect.equal [ CloseBuildEventStream, FetchBuildPlanAndResources 1 ]
        , test "render anyway renders the whole log" <|
            \_ ->
                loaded
                    |> receive [ logOfSize (Output.largeLogThreshold + 1) ]
                    |> Output.renderLargeLog
                    |> Tuple.first
                    |> Output.planAndResourcesFetched 1
                        ( { id = "plan", step = Concourse.BuildStepTask "step" }
                        , { inputs = [], outputs = [] }
                        )
                    |> Tuple.first
                    |> receive [ logOfSize (Output.largeLogThreshold + 1) ]
                    |> Expect.all
                        [ logLines >> Expect.equal (Just 1)
                        , view >> Query.hasNot notice
                        ]
        , test "render anyway click reloads the log on the build page" <|
            \_ ->
                Common.init "/builds/1"
                    |> Application.handleCallback
                        (Callback.BuildFetched <| Ok <| Data.jobBuild BuildStatusFailed)
                    |> Tuple.first
                    |> clickRenderAnyway
                    |> Expect.equal [ CloseBuildEventStream, FetchBuildPlanAndResources 1 ]
        , test "render anyway click reloads the log on the resource page" <|
            \_ ->
                Common.init "/teams/t/pipelines/p/resources/r"
                    |> Application.handleCallback
                        (Callback.ResourceFetched <|
                            Ok
                                (Data.resource Nothing
                                    |> Data.withBuild (Just (Data.jobBuild BuildStatusFailed))
                                )
                        )
                    |> Tuple.first
                    |> clickRenderAnyway
                    |> Expect.equal [ CloseBuildEventStream, FetchBuildPlanAndResources 1 ]
        ]
